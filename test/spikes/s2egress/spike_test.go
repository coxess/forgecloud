//go:build spike

// Spike S-2: do the egress rules block what they claim for fetch and build?
// Probe containers reach targets that are shown to be reachable without the
// rules. It needs root, Docker, iptables and the Internet.
package s2egress

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/build"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/egress"
	"github.com/coxess/forgecloud/internal/agent/policy"
)

var apps = netip.MustParsePrefix("10.213.0.0/16")

type rig struct {
	docker *dockerx.Client
	guard  *egress.Guard
	resolv string
}

func command(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// probe runs one command in a container shaped like the fetch container and
// reports whether it succeeded.
func (r rig) probe(t *testing.T, network string, argv ...string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out strings.Builder
	exit, err := r.docker.BuildRun(ctx, dockerx.BuildContainer{
		Name: "forgecloud-probe", Image: build.BuildKitImage, User: "1000:1000", Network: network,
		Entrypoint: argv[:1], Cmd: argv[1:],
		Mounts:      []dockerx.BuildMount{{Source: r.resolv, Target: "/etc/resolv.conf", ReadOnly: true}},
		MemoryBytes: 256 << 20, NanoCPUs: 1e9, PidsLimit: 64, Confined: true,
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %v: exit %d %s", network, argv, exit.Code, out.String())
	return exit.Code == 0
}

func (r rig) connects(t *testing.T, network, target string) bool {
	t.Helper()
	host, port, err := net.SplitHostPort(target)
	if err != nil {
		t.Fatal(err)
	}
	return r.probe(t, network, "nc", "-z", "-w", "5", host, port)
}

func listen(t *testing.T, address string) {
	t.Helper()
	l, err := net.Listen("tcp4", address)
	// An existing listener serves as well: the control probe below shows that
	// the port answers.
	if errors.Is(err, syscall.EADDRINUSE) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
}

// hostAddress is the address of the interface with the default route.
func hostAddress(t *testing.T) string {
	t.Helper()
	c, err := net.Dial("udp4", "1.1.1.1:53")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// server starts a container that accepts connections on port 80 and returns
// its address.
func server(t *testing.T, name string, args ...string) string {
	t.Helper()
	run := append([]string{"run", "-d", "--name", name, "--user", "0", "--entrypoint", "nc"}, args...)
	command(t, "docker", append(run, build.BuildKitImage, "-lk", "-p", "80", "-e", "cat")...)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	return command(t, "docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
}

func setup(t *testing.T) rig {
	t.Helper()
	docker, err := dockerx.New(dockerx.DefaultSocket)
	if err != nil {
		t.Fatal(err)
	}
	if err := docker.BuildEnsureImage(t.Context(), build.BuildKitImage); err != nil {
		t.Fatal(err)
	}
	resolv := filepath.Join(t.TempDir(), "resolv.conf")
	var lines strings.Builder
	for _, a := range egress.Resolvers {
		lines.WriteString("nameserver " + a.String() + "\n")
	}
	if err := os.WriteFile(resolv, []byte(lines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(resolv, 0o644); err != nil {
		t.Fatal(err)
	}
	return rig{docker: docker, guard: egress.New(docker, nil), resolv: resolv}
}

func TestEgress(t *testing.T) {
	r := setup(t)
	listen(t, "0.0.0.0:80")
	host := hostAddress(t)
	// Not the wildcard: some runner images hold 443 on another address.
	listen(t, host+":443")
	neighbour := server(t, "spike-neighbour")
	server(t, "spike-published", "-p", "8081:80")

	// Without the rules, from Docker's default bridge: the targets are real.
	denied := map[string]string{
		"host, its own address":        host + ":443",
		"host, docker0":                "172.17.0.1:80",
		"private container":            neighbour + ":80",
		"published port through NAT":   host + ":8081",
		"cloud metadata service":       "169.254.169.254:80",
		"port 22 of a public Git host": "github.com:22",
	}
	for name, target := range denied {
		if !r.connects(t, "bridge", target) {
			t.Errorf("control: %s (%s) is not reachable, so blocking it proves nothing", name, target)
		}
	}

	if err := r.guard.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	// A second run must leave the rules as they are.
	if err := r.guard.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	denied["host, build bridge"] = "10.214.0.1:80"
	denied["Azure host address"] = "168.63.129.16:80"

	check := func(t *testing.T) {
		for _, target := range []string{"github.com:443", "github.com:80"} {
			if !r.connects(t, egress.Network, target) {
				t.Errorf("%s is blocked", target)
			}
		}
		for name, target := range denied {
			if r.connects(t, egress.Network, target) {
				t.Errorf("REACHED %s (%s)", name, target)
			}
		}
		if !r.probe(t, egress.Network, "nslookup", "github.com", "1.1.1.1") {
			t.Error("the configured resolver does not answer")
		}
		if r.probe(t, egress.Network, "nslookup", "github.com", "8.8.8.8") {
			t.Error("another resolver answers")
		}
	}
	t.Run("rules installed", check)

	// Docker rebuilds its chains on restart. The check before a build has to
	// leave them in force.
	command(t, "systemctl", "restart", "docker")
	command(t, "docker", "start", "spike-neighbour", "spike-published")
	if err := r.guard.Ensure(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Run("after a Docker restart", check)

	// The same from a RUN step of a real build.
	t.Run("build step", func(t *testing.T) {
		secrets, err := os.MkdirTemp("/run", "forgecloud-spike-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(secrets) })
		engine := build.New(build.Options{
			Docker: r.docker, Guard: r.guard, Policy: policy.Default(), WorkDir: t.TempDir(), SecretDir: secrets,
		})
		var blocked []string
		for _, target := range denied {
			blocked = append(blocked, target)
		}
		var log strings.Builder
		_, err = engine.Build(t.Context(), build.Request{
			JobID: "job-egress", DeploymentID: "dep-egress", ApplicationID: "app-egress",
			RepoURL:    "https://github.com/" + os.Getenv("SPIKE_REPO"),
			Branch:     os.Getenv("SPIKE_BRANCH"),
			ContextDir: "test/spikes/s1buildkit/fixtures/egress",
			Secrets:    map[string][]byte{"BLOCKED": []byte(strings.Join(blocked, " "))},
			Log:        io.MultiWriter(&log),
		})
		t.Log(log.String())
		if err != nil {
			t.Fatal(err)
		}
	})

	t.Run("application networks", func(t *testing.T) {
		command(t, "docker", "network", "create", "--subnet", "10.213.0.0/26", "spike-apps")
		t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", "spike-apps").Run() })
		app := server(t, "spike-app", "--network", "spike-apps")
		if !r.connects(t, "spike-apps", "10.213.0.1:80") {
			t.Error("control: the host is not reachable from the application network")
		}
		if err := r.guard.EnsureApps(t.Context(), apps); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{"10.213.0.1:80", host + ":443", "169.254.169.254:80"} {
			if r.connects(t, "spike-apps", target) {
				t.Errorf("REACHED %s", target)
			}
		}
		if !r.connects(t, "spike-apps", "github.com:443") {
			t.Error("applications lost the Internet")
		}
		// The health probe: the host opens, the container replies.
		c, err := net.DialTimeout("tcp", app+":80", 5*time.Second)
		if err != nil {
			t.Fatalf("the host cannot reach the application: %v", err)
		}
		defer c.Close()
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != nil {
			t.Fatalf("no reply from the application: %v", err)
		}
	})

	for _, chain := range []string{"DOCKER-USER", "INPUT", "FORGECLOUD-BUILD"} {
		t.Log(command(t, "iptables", "-w", "-v", "-n", "-L", chain))
	}
}
