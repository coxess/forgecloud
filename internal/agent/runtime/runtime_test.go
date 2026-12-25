package runtime

import (
	"context"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/agent/router"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// fakeDocker stands in for the Engine: no Docker is available to tests.
type fakeDocker struct {
	mu         sync.Mutex
	containers map[string]*dockerx.Container
	specs      map[string]dockerx.ContainerSpec
	networks   []dockerx.Network
	events     []string
	next       int
	// exit makes a container exit as soon as it starts.
	exit map[string]bool
}

func newFake() *fakeDocker {
	return &fakeDocker{containers: map[string]*dockerx.Container{}, specs: map[string]dockerx.ContainerSpec{}, exit: map[string]bool{}}
}

func (f *fakeDocker) log(e string) { f.events = append(f.events, e) }

func (f *fakeDocker) Networks(context.Context) ([]dockerx.Network, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.networks), nil
}
func (f *fakeDocker) CreateNetwork(_ context.Context, name string, subnet netip.Prefix, labels map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.networks = append(f.networks, dockerx.Network{Name: name, Subnets: []netip.Prefix{subnet}, Labels: labels})
	return nil
}
func (f *fakeDocker) ip() netip.Addr {
	f.next++
	return netip.AddrFrom4([4]byte{10, 213, 1, byte(f.next)})
}
func (f *fakeDocker) Connect(_ context.Context, network, name string, _ []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return dockerx.ErrNotFound
	}
	if !c.IPs[network].IsValid() {
		c.IPs[network] = f.ip()
	}
	return nil
}
func (f *fakeDocker) Create(_ context.Context, s dockerx.ContainerSpec) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs[s.Name] = s
	f.containers[s.Name] = &dockerx.Container{ID: s.Name, Name: s.Name, Labels: s.Labels, State: "created", IPs: map[string]netip.Addr{s.Network: f.ip()}}
	return nil
}
func (f *fakeDocker) set(name, state, event string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return dockerx.ErrNotFound
	}
	if f.exit[name] && state == "running" {
		state = "exited"
	}
	c.State = state
	f.log(event + " " + name)
	return nil
}
func (f *fakeDocker) Start(_ context.Context, n string) error { return f.set(n, "running", "start") }
func (f *fakeDocker) Stop(_ context.Context, n string, _ time.Duration) error {
	return f.set(n, "exited", "stop")
}
func (f *fakeDocker) Restart(_ context.Context, n string, _ time.Duration) error {
	return f.set(n, "running", "restart")
}
func (f *fakeDocker) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.containers[name] != nil {
		f.log("remove " + name)
		delete(f.containers, name)
	}
	return nil
}
func (f *fakeDocker) Inspect(_ context.Context, name string) (dockerx.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.containers[name]
	if c == nil {
		return dockerx.Container{}, dockerx.ErrNotFound
	}
	return *c, nil
}
func (f *fakeDocker) List(_ context.Context, k, v string) ([]dockerx.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dockerx.Container
	for _, c := range f.containers {
		if c.Labels[k] == v {
			out = append(out, *c)
		}
	}
	return out, nil
}
func (f *fakeDocker) Logs(_ context.Context, _ string, _ int, _ bool, out, _ io.Writer) error {
	_, err := io.WriteString(out, "boom\n")
	return err
}
func (f *fakeDocker) CreateVolume(context.Context, string, map[string]string) error { return nil }
func (f *fakeDocker) RemoveVolume(context.Context, string) error                    { return nil }
func (f *fakeDocker) ImageExists(_ context.Context, ref string) (bool, error) {
	return ref != "sha256:gone", nil
}
func (f *fakeDocker) PullImage(context.Context, string) error { return nil }
func (f *fakeDocker) Images(context.Context, string, string) ([]dockerx.Image, error) {
	return nil, nil
}
func (f *fakeDocker) RemoveImage(context.Context, string) error { return nil }

type probe func(netip.AddrPort) error

func (p probe) Probe(_ context.Context, a netip.AddrPort, _ string) error { return p(a) }

type report struct {
	onPhase func(agentv1.DeploymentPhase) error
}

func (r report) Phase(p agentv1.DeploymentPhase) error {
	if r.onPhase != nil {
		return r.onPhase(p)
	}
	return nil
}
func (report) System(string)                      {}
func (report) Output(agentv1.LogStream) io.Writer { return io.Discard }

type env struct {
	*Runtime
	docker  *fakeDocker
	healthy error
	dir     string
	loads   int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{docker: newFake(), dir: t.TempDir()}
	state, err := OpenState(filepath.Join(e.dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	routes := &router.Router{Store: state, Load: func(context.Context, []byte) error { e.loads++; return nil }}
	e.Runtime, err = New(Options{
		Docker: e.docker, State: state, Router: routes, Policy: policy.Default(), Dir: e.dir,
		Routes:  func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("10.213.0.0/26")}, nil },
		Probe:   probe(func(netip.AddrPort) error { return e.healthy }),
		Timings: Timings{Probe: time.Millisecond, Drain: time.Millisecond, HealthWindow: 100 * time.Millisecond},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func spec(dep int, volume bool) *agentv1.DeploySpec {
	s := &agentv1.DeploySpec{
		DeploymentId: "d" + strconv.Itoa(dep), ApplicationId: "app", ProjectId: "p", ApplicationSlug: "web",
		Runtime: &agentv1.RuntimeSpec{ContainerPort: 8080, Env: []*agentv1.EnvVar{{Key: "PORT", Value: "1"}}},
	}
	if volume {
		s.Runtime.Volumes = []*agentv1.VolumeMount{{VolumeId: "v1", MountPath: "/data"}}
	}
	return s
}

func (e *env) upstream(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dir, "upstreams", "app"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (e *env) deploy(t *testing.T, s *agentv1.DeploySpec) {
	t.Helper()
	warnings, err := e.Deploy(t.Context(), s, "sha256:"+s.DeploymentId, report{})
	if err != nil || len(warnings) > 0 {
		t.Fatal(err, warnings)
	}
}

func TestDeploySwitchesAndRemovesOld(t *testing.T) {
	e := newEnv(t)
	e.deploy(t, spec(1, false))
	e.deploy(t, spec(2, false))
	if got := e.upstream(t); got != "fc-d2:8080" {
		t.Errorf("upstream %q", got)
	}
	if _, ok := e.docker.containers["fc-d1"]; ok {
		t.Error("the old container is still there")
	}
	got := e.docker.specs["fc-d2"]
	if !slices.Equal(got.Env, []string{"PORT=8080"}) || got.MemoryBytes != 512<<20 || got.Network != "fc-proj-p" {
		t.Errorf("spec %+v", got)
	}
	if !e.docker.containers["forgecloud-caddy"].IPs["fc-ingress-p"].IsValid() {
		t.Error("caddy did not join the ingress network")
	}
	if first := e.docker.networks[0].Subnets[0].String(); first == "10.213.0.0/26" {
		t.Error("a subnet overlaps a host route")
	}
	if e.loads != 1 {
		t.Errorf("%d caddy loads, deployments must not load", e.loads)
	}
}

func TestFailureKeepsOldServing(t *testing.T) {
	for name, tc := range map[string]struct {
		volume bool
		break_ func(*env)
		code   string
	}{
		"unhealthy":            {false, func(e *env) { e.healthy = errors.New("503") }, CodeHealthTimeout},
		"exited":               {false, func(e *env) { e.docker.exit["fc-d2"] = true }, CodeExited},
		"unhealthy stop-first": {true, func(e *env) { e.healthy = errors.New("503") }, CodeHealthTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.deploy(t, spec(1, tc.volume))
			tc.break_(e)
			_, err := e.Deploy(t.Context(), spec(2, tc.volume), "sha256:d2", report{})
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != tc.code {
				t.Fatal(err)
			}
			if e.upstream(t) != "fc-d1:8080" || e.docker.containers["fc-d1"].State != "running" || e.docker.containers["fc-d2"] != nil {
				t.Errorf("events %v", e.docker.events)
			}
			stopped := slices.Contains(e.docker.events, "stop fc-d1")
			if stopped != tc.volume {
				t.Errorf("old stopped: %v, events %v", stopped, e.docker.events)
			}
		})
	}
}

func TestCancelAtRoutingKeepsOld(t *testing.T) {
	e := newEnv(t)
	e.deploy(t, spec(1, false))
	cancelled := errors.New("cancelled")
	_, err := e.Deploy(t.Context(), spec(2, false), "sha256:d2", report{func(p agentv1.DeploymentPhase) error {
		if p == agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING {
			return cancelled
		}
		return nil
	}})
	if !errors.Is(err, cancelled) || e.upstream(t) != "fc-d1:8080" || e.docker.containers["fc-d2"] != nil {
		t.Error(err, e.docker.events)
	}
}

func TestMissingImageAndFirewall(t *testing.T) {
	e := newEnv(t)
	var failure *Error
	if _, err := e.Deploy(t.Context(), spec(1, false), "sha256:gone", report{}); !errors.As(err, &failure) || failure.Code != CodeImageNotAvailable {
		t.Error(err)
	}
	e.o.Guard = func(context.Context, netip.Prefix) error { return errors.New("no iptables") }
	if _, err := e.Deploy(t.Context(), spec(1, false), "sha256:d1", report{}); err == nil || len(e.docker.containers) > 0 {
		t.Error("an application was started without firewall rules", err)
	}
}

func TestRecover(t *testing.T) {
	// Interrupted before the switch: the old version is started again.
	e := newEnv(t)
	e.deploy(t, spec(1, true))
	ctx := t.Context()
	_ = e.docker.Stop(ctx, "fc-d1", 0)
	_ = e.docker.Create(ctx, e.containerSpec(spec(2, true), "sha256:d2"))
	switched, _, err := e.Recover(ctx, "app", "d2")
	if err != nil || switched || e.docker.containers["fc-d1"].State != "running" || e.docker.containers["fc-d2"] != nil {
		t.Fatal(switched, err, e.docker.events)
	}
	// Interrupted after the switch: the upstream file is authoritative.
	_ = e.docker.Create(ctx, e.containerSpec(spec(2, true), "sha256:d2"))
	_ = e.o.State.Update("app", func(a *App) { a.Pending = &Release{DeploymentID: "d2", ProjectID: "p", Port: 8080} })
	if err := e.upstreams.Set("app", "fc-d2", 8080); err != nil {
		t.Fatal(err)
	}
	switched, _, err = e.Recover(ctx, "app", "d2")
	state, _ := e.o.State.App("app")
	if err != nil || !switched || state.Active.DeploymentID != "d2" || e.docker.containers["fc-d1"] != nil {
		t.Fatal(switched, err, e.docker.events)
	}
}

func TestStopStartRemove(t *testing.T) {
	e := newEnv(t)
	e.deploy(t, spec(1, true))
	ctx := t.Context()
	if err := e.RemoveVolume(ctx, "app", "v1"); err == nil {
		t.Error("removed the volume of a running application")
	}
	if err := e.Stop(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	if got := e.Containers(ctx); got[0].Status != agentv1.ApplicationStatus_APPLICATION_STATUS_STOPPED {
		t.Error(got)
	}
	if err := e.Start(ctx, "app"); err != nil {
		t.Fatal(err)
	}
	e.healthy = errors.New("down")
	for range 3 {
		e.CheckHealth(ctx)
	}
	if got := e.Containers(ctx); got[0].Status != agentv1.ApplicationStatus_APPLICATION_STATUS_UNHEALTHY {
		t.Error(got)
	}
	if err := e.RemoveApplication(ctx, "app", nil); err != nil {
		t.Fatal(err)
	}
	if len(e.Containers(ctx)) != 0 || e.docker.containers["fc-d1"] != nil {
		t.Error(e.docker.events)
	}
}

func TestHostRoutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "route")
	table := "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\n" +
		"eth0\t00000000\t0100A8C0\t0003\t0\t0\t0\t00000000\n" +
		"docker0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\n"
	if err := os.WriteFile(path, []byte(table), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := HostRoutes(path)
	if err != nil || len(got) != 1 || got[0].String() != "172.17.0.0/16" {
		t.Error(got, err)
	}
}
