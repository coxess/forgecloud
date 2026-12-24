// Package policy is the limits that root sets on this server and the Control
// Plane cannot change. See docs/05-security/security-architecture.md.
package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
)

// MaxBuildSeconds is the build time limit of the build engine. A policy may
// only lower it.
const MaxBuildSeconds = 20 * 60

// Policy is the content of policy.json.
type Policy struct {
	// MaxMemoryMB and MaxCPUMillis cap one container. Zero sets no extra limit.
	MaxMemoryMB  uint32 `json:"max_memory_mb"`
	MaxCPUMillis uint32 `json:"max_cpu_millis"`
	// MaxBuildSeconds caps one image build.
	MaxBuildSeconds uint32 `json:"max_build_seconds"`
	// AllowedGitHosts limits where source is fetched from. Empty allows any.
	AllowedGitHosts []string `json:"allowed_git_hosts"`
	// ApplicationDNS are the resolvers of application containers.
	ApplicationDNS []string `json:"application_dns"`
}

// Default is the policy of a server without policy.json.
func Default() Policy {
	return Policy{
		MaxBuildSeconds: MaxBuildSeconds,
		AllowedGitHosts: []string{},
		ApplicationDNS:  []string{"1.1.1.1", "9.9.9.9"},
	}
}

// Load reads the policy. A missing file gives the default. Anything doubtful is
// an error, so that a mistake never silently removes a limit: unknown fields,
// invalid values, or a file that others than its owner can write.
func Load(path string) (Policy, error) {
	p, err := load(path)
	if err != nil {
		return Policy{}, fmt.Errorf("policy %s: %w", path, err)
	}
	return p, nil
}

func load(path string) (Policy, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Policy{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Policy{}, err
	}
	if !info.Mode().IsRegular() {
		return Policy{}, errors.New("not a regular file")
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return Policy{}, fmt.Errorf("mode %#o lets others change it", perm)
	}
	// Fields that are left out keep their default.
	p := Default()
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&p); err != nil {
		return Policy{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Policy{}, errors.New("data after the policy object")
	}
	return p, p.validate()
}

var hostName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)

// validate checks the values and normalises host names.
func (p *Policy) validate() error {
	if p.MaxBuildSeconds == 0 || p.MaxBuildSeconds > MaxBuildSeconds {
		return fmt.Errorf("max_build_seconds must be between 1 and %d", MaxBuildSeconds)
	}
	for i, host := range p.AllowedGitHosts {
		host = strings.ToLower(strings.TrimSuffix(host, "."))
		if _, err := netip.ParseAddr(host); err != nil && (len(host) > 253 || !hostName.MatchString(host)) {
			return fmt.Errorf("allowed_git_hosts: %q is not a host name", p.AllowedGitHosts[i])
		}
		p.AllowedGitHosts[i] = host
	}
	if len(p.ApplicationDNS) == 0 {
		return errors.New("application_dns needs at least one resolver")
	}
	for _, server := range p.ApplicationDNS {
		// ForgeCloud networks are IPv4 only, and containers cannot reach the
		// host's loopback or link-local addresses.
		addr, err := netip.ParseAddr(server)
		if err != nil || !addr.Is4() || addr.IsLoopback() || addr.IsUnspecified() || addr.IsMulticast() || addr.IsLinkLocalUnicast() {
			return fmt.Errorf("application_dns: %q is not a usable IPv4 resolver", server)
		}
	}
	return nil
}

// AllowsGitHost reports whether source may be fetched from host, a name or
// address without a port.
func (p Policy) AllowsGitHost(host string) bool {
	if len(p.AllowedGitHosts) == 0 {
		return true
	}
	return slices.Contains(p.AllowedGitHosts, strings.ToLower(strings.TrimSuffix(host, ".")))
}

// CheckResources refuses a container asking for more than the server allows.
func (p Policy) CheckResources(memoryMB, cpuMillis uint32) error {
	if p.MaxMemoryMB > 0 && memoryMB > p.MaxMemoryMB {
		return fmt.Errorf("%d MB of memory exceeds the local limit of %d MB", memoryMB, p.MaxMemoryMB)
	}
	if p.MaxCPUMillis > 0 && cpuMillis > p.MaxCPUMillis {
		return fmt.Errorf("%d millicores exceed the local limit of %d", cpuMillis, p.MaxCPUMillis)
	}
	return nil
}
