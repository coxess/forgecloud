// Package runtime runs application containers: networks, rollout, health gate
// and lifecycle. See docs/02-architecture/deployment-engine.md.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/agent/router"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Docker is what the runtime needs from the Docker Engine.
type Docker interface {
	Networks(ctx context.Context) ([]dockerx.Network, error)
	CreateNetwork(ctx context.Context, name string, subnet netip.Prefix, labels map[string]string) error
	Connect(ctx context.Context, network, container string, aliases []string) error
	Create(ctx context.Context, spec dockerx.ContainerSpec) error
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string, grace time.Duration) error
	Restart(ctx context.Context, name string, grace time.Duration) error
	Remove(ctx context.Context, name string) error
	Inspect(ctx context.Context, name string) (dockerx.Container, error)
	List(ctx context.Context, key, value string) ([]dockerx.Container, error)
	Logs(ctx context.Context, name string, tail int, follow bool, stdout, stderr io.Writer) error
	CreateVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
	ImageExists(ctx context.Context, ref string) (bool, error)
	PullImage(ctx context.Context, ref string) error
	Images(ctx context.Context, key, value string) ([]dockerx.Image, error)
	RemoveImage(ctx context.Context, id string) error
}

// Labels of every object the agent manages.
const (
	LabelManaged    = "forgecloud.managed"
	LabelProject    = "forgecloud.project_id"
	LabelApp        = "forgecloud.application_id"
	LabelDeployment = "forgecloud.deployment_id"
)

// CaddyImage is the version measured in spike S-3, pinned by the digest of its
// multi-platform index.
const CaddyImage = "caddy:2.11.9@sha256:ba5419d52b77fc3e52d78418342ed27f009d9d36dbae790d12a5dfbbde1b4ab7"

const (
	caddyName    = "forgecloud-caddy"
	edgeNetwork  = "fc-edge"
	keepImages   = 5
	defaultMemMB = 512
	defaultCPU   = 1000
	pidsLimit    = 512
)

var capabilities = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "KILL", "NET_BIND_SERVICE", "SETGID", "SETUID"}

// Timings are the rollout intervals. A zero field takes its default.
type Timings struct {
	Probe        time.Duration // 2 s between probes during a deployment
	HealthWindow time.Duration // 60 s when the job sets none
	Monitor      time.Duration // 30 s between probes afterwards
	Drain        time.Duration // 2 s before the old container is stopped
	StopGrace    time.Duration // 30 s between SIGTERM and SIGKILL
}

func (t Timings) withDefaults() Timings {
	or := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	or(&t.Probe, 2*time.Second)
	or(&t.HealthWindow, 60*time.Second)
	or(&t.Monitor, 30*time.Second)
	or(&t.Drain, 2*time.Second)
	or(&t.StopGrace, 30*time.Second)
	return t
}

// Options configure a Runtime.
type Options struct {
	Docker Docker
	State  *State
	Router *router.Router
	Policy policy.Policy
	// Dir is the agent's state directory. Upstream files, the Caddy admin
	// socket and Caddy's data live under it.
	Dir     string
	Subnets netip.Prefix // 10.213.0.0/16
	// Routes lists the host's routes, which new subnets must not overlap.
	Routes func() ([]netip.Prefix, error)
	// Guard installs the firewall rules of application containers. No
	// application container is started while it fails.
	Guard   func(ctx context.Context, subnets netip.Prefix) error
	Probe   Prober
	Timings Timings
	Logger  *slog.Logger
}

// Runtime manages the containers of this server.
type Runtime struct {
	o         Options
	upstreams router.Upstreams

	netMu   sync.Mutex // network creation and subnet allocation
	caddyMu sync.Mutex
	caddy   string // identity of the Caddy start last configured

	healthMu sync.Mutex
	failures map[string]int
}

// New validates the options.
func New(o Options) (*Runtime, error) {
	if o.Docker == nil || o.State == nil || o.Router == nil || o.Dir == "" {
		return nil, errors.New("runtime: docker, state, router and directory are required")
	}
	if !o.Subnets.IsValid() {
		o.Subnets = netip.MustParsePrefix("10.213.0.0/16")
	}
	if o.Routes == nil {
		o.Routes = func() ([]netip.Prefix, error) { return HostRoutes("/proc/net/route") }
	}
	if o.Guard == nil {
		o.Guard = func(context.Context, netip.Prefix) error { return nil }
	}
	if o.Probe == nil {
		o.Probe = NetProbe{}
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	o.Timings = o.Timings.withDefaults()
	return &Runtime{o: o, upstreams: router.Upstreams{Dir: filepath.Join(o.Dir, "upstreams")}, failures: map[string]int{}}, nil
}

func containerName(deployment string) string { return "fc-" + deployment }
func projectNetwork(project string) string   { return "fc-proj-" + project }
func ingressNetwork(project string) string   { return "fc-ingress-" + project }
func volumeName(id string) string            { return "fc-vol-" + id }

var (
	idPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,59}$`)
	slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	envKey      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Failure codes of docs/02-architecture/deployment-engine.md.
const (
	CodeImageNotAvailable = "image_not_available"
	CodeStartFailed       = "container_start_failed"
	CodeExited            = "container_exited"
	CodeHealthTimeout     = "health_check_timeout"
	CodeRouteFailed       = "route_apply_failed"
	CodePolicy            = "policy_violation"
)

// Error is a failure with its code for the job result.
type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

func fail(code string, err error) error { return &Error{Code: code, Err: err} }

// Check refuses a deployment that is malformed or exceeds local policy.
func (r *Runtime) Check(spec *agentv1.DeploySpec) error {
	for _, id := range []string{spec.GetDeploymentId(), spec.GetApplicationId(), spec.GetProjectId()} {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("invalid identifier %q", id)
		}
	}
	if !slugPattern.MatchString(spec.GetApplicationSlug()) {
		return fmt.Errorf("invalid application slug %q", spec.GetApplicationSlug())
	}
	rt := spec.GetRuntime()
	if p := rt.GetContainerPort(); p == 0 || p > 65535 {
		return fmt.Errorf("invalid container port %d", p)
	}
	if h := rt.GetHealthPath(); h != "" && !strings.HasPrefix(h, "/") {
		return errors.New("the health path must start with /")
	}
	if rt.GetHealthTimeoutSeconds() > 600 {
		return errors.New("the health window is at most 600 s")
	}
	for _, e := range rt.GetEnv() {
		if !envKey.MatchString(e.GetKey()) {
			return fmt.Errorf("invalid variable name %q", e.GetKey())
		}
	}
	for _, v := range rt.GetVolumes() {
		if !idPattern.MatchString(v.GetVolumeId()) {
			return fmt.Errorf("invalid volume ID %q", v.GetVolumeId())
		}
		if err := checkMountPath(v.GetMountPath()); err != nil {
			return err
		}
	}
	return r.o.Policy.CheckResources(rt.GetMemoryMb(), rt.GetCpuMillis())
}

func checkMountPath(p string) error {
	bad := !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/"
	for _, dir := range []string{"/proc", "/sys", "/dev", "/etc"} {
		bad = bad || p == dir || strings.HasPrefix(p, dir+"/")
	}
	if bad {
		return fmt.Errorf("mount path %q is not allowed", p)
	}
	return nil
}

// containerSpec builds the specification from the inputs of the Control Plane.
func (r *Runtime) containerSpec(spec *agentv1.DeploySpec, image string) dockerx.ContainerSpec {
	rt := spec.GetRuntime()
	limit := func(v, def, ceiling uint32) int64 {
		if v == 0 {
			v = def
			if ceiling > 0 {
				v = min(v, ceiling)
			}
		}
		return int64(v)
	}
	var env []string
	for _, e := range rt.GetEnv() {
		if e.GetKey() != "PORT" {
			env = append(env, e.GetKey()+"="+e.GetValue())
		}
	}
	env = append(env, fmt.Sprintf("PORT=%d", rt.GetContainerPort()))
	out := dockerx.ContainerSpec{
		Name:  containerName(spec.GetDeploymentId()),
		Image: image,
		Env:   env,
		Labels: map[string]string{
			LabelManaged: "true", LabelProject: spec.GetProjectId(),
			LabelApp: spec.GetApplicationId(), LabelDeployment: spec.GetDeploymentId(),
		},
		Network:     projectNetwork(spec.GetProjectId()),
		Aliases:     []string{spec.GetApplicationSlug()},
		MemoryBytes: limit(rt.GetMemoryMb(), defaultMemMB, r.o.Policy.MaxMemoryMB) << 20,
		NanoCPUs:    limit(rt.GetCpuMillis(), defaultCPU, r.o.Policy.MaxCPUMillis) * 1_000_000,
		PidsLimit:   pidsLimit,
		CapAdd:      slices.Clone(capabilities),
		DNS:         r.dns(),
		// ForgeCloud networks are IPv4 only, and so are its firewall rules.
		Sysctls: map[string]string{"net.ipv6.conf.all.disable_ipv6": "1"},
	}
	for _, v := range rt.GetVolumes() {
		out.Volumes = append(out.Volumes, dockerx.Mount{Source: volumeName(v.GetVolumeId()), Target: v.GetMountPath()})
	}
	return out
}

func (r *Runtime) dns() []netip.Addr {
	var out []netip.Addr
	for _, s := range r.o.Policy.ApplicationDNS {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func (r *Runtime) guard(ctx context.Context) error {
	if err := r.o.Guard(ctx, r.o.Subnets); err != nil {
		return fail(CodeStartFailed, fmt.Errorf("firewall rules: %w", err))
	}
	return nil
}
