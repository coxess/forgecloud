// Package egress installs the firewall rules of the build and application
// networks. See docs/05-security/security-architecture.md#network-controls.
package egress

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// The build network. Application networks use 10.213.0.0/16.
const (
	Network = "forgecloud-build"
	Bridge  = "fc-build0"
)

const (
	buildChain = "FORGECLOUD-BUILD"
	appForward = "FORGECLOUD-APPS"
	appInput   = "FORGECLOUD-APPS-IN"
)

// Subnet is the address range of the build network.
var Subnet = netip.MustParsePrefix("10.214.0.0/24")

// Resolvers answer DNS for fetch and build. A host's own resolver may be on a
// blocked address, so these are explicit.
var Resolvers = []netip.Addr{netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("9.9.9.9")}

// denied are the destinations no build may reach: this network, private,
// carrier-grade NAT, loopback, link-local with the metadata services,
// documentation, benchmarking, multicast, reserved, and the Azure host address.
var denied = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16",
	"172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16",
	"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
	"168.63.129.16/32",
}

// Docker creates the build network.
type Docker interface {
	EgressEnsureNetwork(ctx context.Context, name, bridge string, subnet netip.Prefix) error
}

// Runner runs one firewall tool with fixed arguments.
type Runner func(ctx context.Context, stdin, name string, args ...string) (string, error)

// Guard keeps the build network and the rules in place.
type Guard struct {
	docker Docker
	run    Runner
	mu     sync.Mutex
}

// New returns a guard. A nil run executes the host's tools.
func New(docker Docker, run Runner) *Guard {
	if run == nil {
		run = execute
	}
	return &Guard{docker: docker, run: run}
}

func execute(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// buildRules are the rules of the build chain, in order.
func buildRules() []string {
	var rules []string
	for _, p := range denied {
		rules = append(rules, "-d "+p+" -j DROP")
	}
	for _, r := range Resolvers {
		for _, proto := range []string{"udp", "tcp"} {
			rules = append(rules, "-d "+r.String()+"/32 -p "+proto+" --dport 53 -j RETURN")
		}
	}
	return append(rules, "-p tcp --dport 80 -j RETURN", "-p tcp --dport 443 -j RETURN", "-j DROP")
}

// restoreInput declares each chain, which empties it, and fills it again. With
// --noflush the other chains stay, and the change is atomic.
func restoreInput(chains map[string][]string) string {
	var b strings.Builder
	b.WriteString("*filter\n")
	names := slices.Sorted(maps.Keys(chains))
	for _, name := range names {
		b.WriteString(":" + name + " - [0:0]\n")
	}
	for _, name := range names {
		for _, rule := range chains[name] {
			b.WriteString("-A " + name + " " + rule + "\n")
		}
	}
	b.WriteString("COMMIT\n")
	return b.String()
}

// Ensure creates the build network and installs its rules. It is called at
// start and before every build, and a build is refused when it fails.
//
// Allowed packets return to DOCKER-USER, so that Docker's own rules for the
// bridge still apply to them.
func (g *Guard) Ensure(ctx context.Context) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.docker.EgressEnsureNetwork(ctx, Network, Bridge, Subnet); err != nil {
		return err
	}
	from := []string{"-i", Bridge}
	return g.install(ctx, restoreInput(map[string][]string{buildChain: buildRules()}), []jump{
		// Forwarded traffic, then traffic to the host itself, including its
		// public addresses.
		{"iptables", "DOCKER-USER", from, buildChain},
		{"iptables", "INPUT", from, "DROP"},
		// The network is IPv4 only. This closes the link-local addresses.
		{"ip6tables", "INPUT", from, "DROP"},
		{"ip6tables", "FORWARD", from, "DROP"},
	})
}

// EnsureApps blocks application containers, those with an address in pool,
// from the link-local range with its metadata services and from the services
// of the host. Replies to connections the host opened, such as health probes,
// still pass. Other private addresses stay reachable.
func (g *Guard) EnsureApps(ctx context.Context, pool netip.Prefix) error {
	if !pool.IsValid() || !pool.Addr().Is4() {
		return fmt.Errorf("egress rules: %s is not an IPv4 pool", pool)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	from := []string{"-s", pool.Masked().String()}
	return g.install(ctx, restoreInput(map[string][]string{
		appForward: {"-d 169.254.0.0/16 -j DROP"},
		appInput:   {"-m conntrack --ctstate RELATED,ESTABLISHED -j RETURN", "-j DROP"},
	}), []jump{
		{"iptables", "DOCKER-USER", from, appForward},
		{"iptables", "INPUT", from, appInput},
	})
}

// jump is a rule at the top of a chain that other software also uses.
type jump struct {
	tool, parent string
	match        []string
	target       string
}

func (g *Guard) install(ctx context.Context, restore string, jumps []jump) error {
	if _, err := g.run(ctx, restore, "iptables-restore", "-w", "--noflush"); err != nil {
		return fmt.Errorf("egress rules: %w", err)
	}
	for _, j := range jumps {
		if err := g.top(ctx, j); err != nil {
			return fmt.Errorf("egress rules: %w", err)
		}
	}
	return nil
}

// ours reports whether a rule is one of the jumps of this package. None of
// them accepts a packet, so their order among themselves does not matter.
func ours(rule string) bool {
	return strings.Contains(rule, "-j FORGECLOUD-") || strings.HasSuffix(rule, "-i "+Bridge+" -j DROP")
}

// top makes sure that nothing but our own jumps precedes j. It inserts before
// it deletes, so the rule is never missing.
func (g *Guard) top(ctx context.Context, j jump) error {
	want := "-A " + j.parent + " " + strings.Join(j.match, " ") + " -j " + j.target
	list, err := g.run(ctx, "", j.tool, "-w", "-S", j.parent)
	if err != nil {
		return err
	}
	var rules []string
	for line := range strings.Lines(list) {
		if strings.HasPrefix(line, "-A ") {
			rules = append(rules, strings.TrimSpace(line))
		}
	}
	for _, rule := range rules {
		if rule == want {
			return nil
		}
		if !ours(rule) {
			break
		}
	}
	insert := append(append([]string{"-w", "-I", j.parent, "1"}, j.match...), "-j", j.target)
	if _, err := g.run(ctx, "", j.tool, insert...); err != nil {
		return err
	}
	// Remove older copies, which are now further down.
	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i] == want {
			// Rule numbers start at 1, and the insert moved every rule down.
			if _, err := g.run(ctx, "", j.tool, "-w", "-D", j.parent, strconv.Itoa(i+2)); err != nil {
				return err
			}
		}
	}
	return nil
}
