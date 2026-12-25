// Package router turns route snapshots into Caddy configuration and switches
// traffic through upstream files. See docs/02-architecture/routing-engine.md
// and ADR-011.
package router

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Paths inside the Caddy container.
const (
	// CaddyUpstreamDir is where the host's upstream directory is mounted.
	CaddyUpstreamDir = "/etc/caddy/upstreams"
	// CaddyAdminDir holds the admin socket.
	CaddyAdminDir = "/run/caddy"
	// AdminSocket is the name of the socket in CaddyAdminDir.
	AdminSocket = "admin.sock"
)

var (
	appIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	hostPattern  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
)

// Upstreams holds one file per application naming its active container.
type Upstreams struct{ Dir string }

func (u Upstreams) path(app string) (string, error) {
	if !appIDPattern.MatchString(app) {
		return "", fmt.Errorf("invalid application ID %q", app)
	}
	return filepath.Join(u.Dir, app), nil
}

// Set points the application at container:port. This is the commit point of a
// deployment.
func (u Upstreams) Set(app, container string, port uint32) error {
	p, err := u.path(app)
	if err != nil {
		return err
	}
	return atomicfile.Write(p, []byte(container+":"+strconv.FormatUint(uint64(port), 10)), 0o644)
}

// Container returns the container the file names, or "" if there is no file.
func (u Upstreams) Container(app string) (string, error) {
	p, err := u.path(app)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	name, _, _ := strings.Cut(strings.TrimSpace(string(data)), ":")
	return name, nil
}

// Remove deletes the file, after which the application's routes answer 503.
func (u Upstreams) Remove(app string) error {
	p, err := u.path(app)
	if err != nil {
		return err
	}
	return atomicfile.Remove(p)
}

type obj = map[string]any

// Render builds the complete Caddy configuration from a snapshot alone.
func Render(s *agentv1.RouteSnapshot) ([]byte, error) {
	routes := []obj{}
	seen := map[string]bool{}
	for _, r := range s.GetRoutes() {
		host, app := r.GetHostname(), r.GetApplicationId()
		if len(host) > 253 || !hostPattern.MatchString(host) || net.ParseIP(host) != nil {
			return nil, fmt.Errorf("invalid hostname %q", host)
		}
		if seen[host] {
			return nil, fmt.Errorf("hostname %q appears twice", host)
		}
		seen[host] = true
		if !appIDPattern.MatchString(app) {
			return nil, fmt.Errorf("invalid application ID %q", app)
		}
		routes = append(routes, obj{
			"match": []obj{{"host": []string{host}}},
			"handle": []obj{{
				"handler":            "reverse_proxy",
				"upstreams":          []obj{{"dial": "{file." + path.Join(CaddyUpstreamDir, app) + "}"}},
				"transport":          obj{"protocol": "http", "keep_alive": obj{"idle_timeout": "4s"}},
				"stream_close_delay": "5m",
			}},
			"terminal": true,
		})
	}
	apps := obj{"http": obj{"servers": obj{"main": obj{
		"listen": []string{":443"},
		"routes": routes,
		// An unreachable upstream, including an application with no running
		// container, answers 503.
		"errors": obj{"routes": []obj{{"handle": []obj{{"handler": "static_response", "status_code": 503}}}}},
	}}}}
	if email := s.GetAcmeEmail(); email != "" {
		apps["tls"] = obj{"automation": obj{"policies": []obj{{"issuers": []obj{{"module": "acme", "email": email}}}}}}
	}
	return json.Marshal(obj{
		// Omitting admin would move the admin API back to TCP.
		"admin":   obj{"listen": "unix/" + path.Join(CaddyAdminDir, AdminSocket)},
		"storage": obj{"module": "file_system", "root": "/data/caddy"},
		"apps":    apps,
	})
}

// Store keeps the last snapshot across restarts.
type Store interface {
	Snapshot() (*agentv1.RouteSnapshot, error)
	SaveSnapshot(*agentv1.RouteSnapshot) error
}

// Router applies snapshots. All loads are serialised, so they cannot race.
type Router struct {
	Store Store
	// Load sends a configuration to Caddy. SocketLoader is the real one.
	Load func(ctx context.Context, config []byte) error
	// Probe reports the certificate served for a hostname. Nil means LocalProbe.
	Probe func(ctx context.Context, hostname string) *agentv1.CertificateState

	mu sync.Mutex
	// failed is the last snapshot, if it could not be applied.
	failed *agentv1.RouteSnapshot
}

// Generation is the generation of the applied snapshot.
func (r *Router) Generation() uint64 {
	s, err := r.Store.Snapshot()
	if err != nil {
		return 0
	}
	return s.GetGeneration()
}

// Apply loads a snapshot and persists it. An older generation than the one held
// is ignored. A snapshot Caddy refuses leaves the previous one in force.
func (r *Router) Apply(ctx context.Context, s *agentv1.RouteSnapshot) *agentv1.RoutesApplied {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.apply(ctx, s)
}

// Refresh retries a snapshot that could not be applied, for example because
// Caddy did not run yet. Otherwise it probes the certificates again, since they
// are issued after the load and can expire later. It returns nil when there is
// nothing to report.
func (r *Router) Refresh(ctx context.Context) *agentv1.RoutesApplied {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed != nil {
		return r.apply(ctx, r.failed)
	}
	s, err := r.Store.Snapshot()
	if err != nil || len(s.GetRoutes()) == 0 {
		return nil
	}
	return &agentv1.RoutesApplied{Generation: s.GetGeneration(), Certificates: r.certificates(ctx, s)}
}

func (r *Router) apply(ctx context.Context, s *agentv1.RouteSnapshot) *agentv1.RoutesApplied {
	offered := s
	out := &agentv1.RoutesApplied{Generation: s.GetGeneration()}
	err := func() error {
		held, err := r.Store.Snapshot()
		if err != nil {
			return err
		}
		if s.GetGeneration() < held.GetGeneration() {
			out.Generation, s = held.GetGeneration(), held
		}
		config, err := Render(s)
		if err != nil {
			return err
		}
		if err := r.Load(ctx, config); err != nil {
			return err
		}
		return r.Store.SaveSnapshot(s)
	}()
	if err != nil {
		r.failed = offered
		out.Error = err.Error()
		return out
	}
	r.failed = nil
	out.Certificates = r.certificates(ctx, s)
	return out
}

func (r *Router) certificates(ctx context.Context, s *agentv1.RouteSnapshot) []*agentv1.CertificateState {
	probe := r.Probe
	if probe == nil {
		probe = LocalProbe
	}
	var out []*agentv1.CertificateState
	for _, route := range s.GetRoutes() {
		out = append(out, probe(ctx, route.GetHostname()))
	}
	return out
}

// Reload loads the held snapshot again, when the agent or Caddy starts.
func (r *Router) Reload(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, err := r.Store.Snapshot()
	if err != nil {
		return err
	}
	config, err := Render(s)
	if err != nil {
		return err
	}
	return r.Load(ctx, config)
}

// SocketLoader posts to Caddy's admin API over its Unix socket.
func SocketLoader(socket string) func(context.Context, []byte) error {
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}
	return func(ctx context.Context, config []byte) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/load", bytes.NewReader(config))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("load caddy configuration: %w", err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(res.Body, 2048))
			return fmt.Errorf("caddy refused the configuration: %s: %s", res.Status, bytes.TrimSpace(body))
		}
		return nil
	}
}

// LocalProbe makes a TLS connection to the local Caddy with the hostname and
// reports whether a trusted, unexpired certificate is served.
func LocalProbe(ctx context.Context, hostname string) *agentv1.CertificateState {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	state := &agentv1.CertificateState{Hostname: hostname}
	d := tls.Dialer{Config: &tls.Config{ServerName: hostname, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", "127.0.0.1:443")
	if err != nil {
		state.Error = err.Error()
		return state
	}
	defer conn.Close()
	if certs := conn.(*tls.Conn).ConnectionState().PeerCertificates; len(certs) > 0 {
		state.Valid, state.NotAfter = true, timestamppb.New(certs[0].NotAfter)
	}
	return state
}
