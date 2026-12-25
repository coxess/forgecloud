package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Prober checks a container once.
type Prober interface {
	// Probe makes an HTTP request when path is set, else a TCP connection.
	Probe(ctx context.Context, addr netip.AddrPort, path string) error
}

// NetProbe is the real Prober.
type NetProbe struct{}

var probeClient = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true, Proxy: nil},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Probe passes a status from 200 to 399, or a successful connection.
func (NetProbe) Probe(ctx context.Context, addr netip.AddrPort, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if path == "" {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr.String())
		if err != nil {
			return err
		}
		return conn.Close()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr.String()+path, nil)
	if err != nil {
		return err
	}
	res, err := probeClient.Do(req)
	if err != nil {
		return err
	}
	_ = res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 399 {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}

func exited(c dockerx.Container) bool {
	return c.State == "exited" || c.State == "dead" || c.State == "restarting" || c.RestartCount > 0
}

// waitHealthy needs 3 consecutive successes within the window. An exited
// container fails at once.
func (r *Runtime) waitHealthy(ctx context.Context, name string, release *Release, window time.Duration, report Reporter) error {
	deadline := time.NewTimer(window)
	defer deadline.Stop()
	tick := time.NewTicker(r.o.Timings.Probe)
	defer tick.Stop()
	successes := 0
	var last error
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-deadline.C:
			r.copyLogs(ctx, name, report)
			return fail(CodeHealthTimeout, fmt.Errorf("not healthy after %s: %v", window, last))
		case <-tick.C:
		}
		c, err := r.o.Docker.Inspect(ctx, name)
		switch {
		case errors.Is(err, dockerx.ErrNotFound):
			return fail(CodeExited, errors.New("the container disappeared"))
		case err != nil:
			last, successes = err, 0
			continue
		case exited(c):
			r.copyLogs(ctx, name, report)
			return fail(CodeExited, fmt.Errorf("the container exited with status %d", c.ExitCode))
		}
		ip := c.IPs[projectNetwork(release.ProjectID)]
		if c.State != "running" || !ip.IsValid() {
			last, successes = errors.New("the container has no address yet"), 0
			continue
		}
		if err := r.o.Probe.Probe(ctx, netip.AddrPortFrom(ip, uint16(release.Port)), release.HealthPath); err != nil {
			last, successes = err, 0
			continue
		}
		if successes++; successes >= 3 {
			report.System("health check passed")
			return nil
		}
	}
}

// copyLogs adds the container's last 100 lines to the deployment log.
func (r *Runtime) copyLogs(ctx context.Context, name string, report Reporter) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, errOut := report.Output(agentv1.LogStream_LOG_STREAM_STDOUT), report.Output(agentv1.LogStream_LOG_STREAM_STDERR)
	if err := r.o.Docker.Logs(ctx, name, 100, false, out, errOut); err != nil {
		report.System("could not read the container's output: " + err.Error())
	}
	for _, w := range []io.Writer{out, errOut} {
		if c, ok := w.(io.Closer); ok {
			_ = c.Close()
		}
	}
}

// Monitor probes active containers until ctx ends and keeps Caddy running. It
// restarts no application: Docker does that for exited ones.
func (r *Runtime) Monitor(ctx context.Context) {
	tick := time.NewTicker(r.o.Timings.Monitor)
	defer tick.Stop()
	for {
		if err := r.guard(ctx); err != nil && ctx.Err() == nil {
			r.o.Logger.Error("application containers are not isolated", "error", err)
		}
		if err := r.EnsureCaddy(ctx); err != nil && ctx.Err() == nil {
			r.o.Logger.Warn("caddy", "error", err)
		}
		r.CheckHealth(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// CheckHealth probes every active container once.
func (r *Runtime) CheckHealth(ctx context.Context) {
	for app, a := range r.o.State.Apps() {
		if a.Active == nil || a.Stopped {
			continue
		}
		c, err := r.o.Docker.Inspect(ctx, containerName(a.Active.DeploymentID))
		ip := c.IPs[projectNetwork(a.Active.ProjectID)]
		if err != nil || c.State != "running" || !ip.IsValid() {
			continue
		}
		err = r.o.Probe.Probe(ctx, netip.AddrPortFrom(ip, uint16(a.Active.Port)), a.Active.HealthPath)
		r.healthMu.Lock()
		if err == nil {
			delete(r.failures, app)
		} else {
			r.failures[app]++
		}
		r.healthMu.Unlock()
	}
}

func (r *Runtime) clearFailures(app string) {
	r.healthMu.Lock()
	defer r.healthMu.Unlock()
	delete(r.failures, app)
}

// Containers reports the state of each managed application for heartbeats.
func (r *Runtime) Containers(ctx context.Context) []*agentv1.ContainerState {
	var out []*agentv1.ContainerState
	for app, a := range r.o.State.Apps() {
		if a.Active == nil {
			continue
		}
		c, err := r.o.Docker.Inspect(ctx, containerName(a.Active.DeploymentID))
		if err != nil && !errors.Is(err, dockerx.ErrNotFound) {
			continue
		}
		r.healthMu.Lock()
		unhealthy := r.failures[app] >= 3
		r.healthMu.Unlock()
		status := agentv1.ApplicationStatus_APPLICATION_STATUS_RUNNING
		switch {
		case a.Stopped:
			status = agentv1.ApplicationStatus_APPLICATION_STATUS_STOPPED
		case c.State != "running":
			status = agentv1.ApplicationStatus_APPLICATION_STATUS_CRASHED
		case unhealthy:
			status = agentv1.ApplicationStatus_APPLICATION_STATUS_UNHEALTHY
		}
		out = append(out, &agentv1.ContainerState{ApplicationId: app, DeploymentId: a.Active.DeploymentID, Status: status})
	}
	return out
}
