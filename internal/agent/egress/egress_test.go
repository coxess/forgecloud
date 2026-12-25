package egress

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type network struct{ err error }

func (n network) EgressEnsureNetwork(context.Context, string, string, netip.Prefix) error {
	return n.err
}

// firewall holds the rules of the shared chains, as iptables -S prints them.
type firewall struct {
	chains   map[string][]string // "tool chain"
	restored []string
}

func (f *firewall) run(_ context.Context, stdin, tool string, args ...string) (string, error) {
	if tool == "iptables-restore" {
		f.restored = append(f.restored, stdin)
		return "", nil
	}
	chain := tool + " " + args[2]
	switch args[1] {
	case "-S":
		return "-P " + args[2] + " ACCEPT\n" + strings.Join(f.chains[chain], "\n"), nil
	case "-I":
		rule := "-A " + args[2] + " " + strings.Join(args[4:], " ")
		f.chains[chain] = slices.Insert(f.chains[chain], 0, rule)
	case "-D":
		n, err := strconv.Atoi(args[3])
		if err != nil {
			return "", err
		}
		f.chains[chain] = slices.Delete(f.chains[chain], n-1, n)
	default:
		return "", errors.New("unexpected " + args[1])
	}
	return "", nil
}

func TestRulesStayOnTop(t *testing.T) {
	foreign := "-A INPUT -p tcp -j ACCEPT"
	f := &firewall{chains: map[string][]string{"iptables INPUT": {foreign}}}
	g := New(network{}, f.run)
	pool := netip.MustParsePrefix("10.213.0.0/16")
	for range 2 {
		if err := errors.Join(g.Ensure(t.Context()), g.EnsureApps(t.Context(), pool)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"-A INPUT -s 10.213.0.0/16 -j FORGECLOUD-APPS-IN",
		"-A INPUT -i fc-build0 -j DROP",
		foreign,
	}
	if got := f.chains["iptables INPUT"]; !slices.Equal(got, want) {
		t.Errorf("INPUT = %q", got)
	}

	// Something puts an ACCEPT in front: the next check moves the rule back
	// up and leaves no copy.
	accept := "-A DOCKER-USER -j ACCEPT"
	f.chains["iptables DOCKER-USER"] = slices.Insert(f.chains["iptables DOCKER-USER"], 0, accept)
	if err := g.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	want = []string{
		"-A DOCKER-USER -i fc-build0 -j FORGECLOUD-BUILD",
		accept,
		"-A DOCKER-USER -s 10.213.0.0/16 -j FORGECLOUD-APPS",
	}
	if got := f.chains["iptables DOCKER-USER"]; !slices.Equal(got, want) {
		t.Errorf("DOCKER-USER = %q", got)
	}
}

func TestBuildRules(t *testing.T) {
	rules := buildRules()
	allow := slices.IndexFunc(rules, func(r string) bool { return strings.HasSuffix(r, "RETURN") })
	for _, p := range []string{"127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10", "224.0.0.0/4"} {
		i := slices.Index(rules, "-d "+p+" -j DROP")
		if i < 0 || i > allow {
			t.Errorf("%s is not dropped before the first allow", p)
		}
	}
	if rules[len(rules)-1] != "-j DROP" {
		t.Error("the chain does not end with DROP")
	}
	// The build network must not overlap the application pool.
	if Subnet.Overlaps(netip.MustParsePrefix("10.213.0.0/16")) {
		t.Error("the build network overlaps the application networks")
	}
}

func TestFailures(t *testing.T) {
	broken := func(context.Context, string, string, ...string) (string, error) { return "", errors.New("no tool") }
	if New(network{}, broken).Ensure(t.Context()) == nil {
		t.Error("no error without iptables")
	}
	if New(network{errors.New("no docker")}, broken).Ensure(t.Context()) == nil {
		t.Error("no error without the network")
	}
	if New(network{}, broken).EnsureApps(t.Context(), netip.Prefix{}) == nil {
		t.Error("an empty pool was accepted")
	}
}
