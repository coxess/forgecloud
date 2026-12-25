// Tests run agent.sh with dash on a pretend server: every file it touches is
// below FORGECLOUD_ROOT, and PATH holds only fake system commands and the few
// real file tools the script uses. They show what the installer decides and
// writes. They say nothing about how a real systemd, Docker, apt or firewall
// behaves.
package install

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	address = "forge.example.com:7443"
	pin     = "sha256:5f9c4ab08cac7457e9111a30e4664920607ea2c115a1433d7be98e97e64244ca"
	token   = "fce_0123456789012345678901234567890123456789012"

	binary   = "usr/local/bin/forgecloud-agent"
	envFile  = "etc/forgecloud-agent/agent.env"
	policy   = "etc/forgecloud-agent/policy.json"
	unitFile = "etc/systemd/system/forgecloud-agent.service"
	identity = "var/lib/forgecloud-agent/identity/identity.pem"
)

// The fake commands append their command line to $FAKE/calls. Other files in
// $FAKE steer what they answer.
var fakes = map[string]string{
	"id":    `cat "$FAKE/uid"`,
	"uname": `cat "$FAKE/machine"`,
	"sleep": `echo "sleep $*" >>"$FAKE/calls"`,
	"ss": `echo "ss $*" >>"$FAKE/calls"
[ -f "$FAKE/listeners" ] || exit 0
case $2 in
"sport = :"*) grep -F ":${2##*:} " "$FAKE/listeners" || true ;;
*) cat "$FAKE/listeners" ;;
esac`,
	"curl": `echo "curl $*" >>"$FAKE/calls"
out= url= probe= proto=
while [ $# -gt 0 ]; do
	case $1 in
	-o) out=$2; shift ;;
	-w) probe=1; shift ;;
	--proto) proto=$2; shift ;;
	--proto-redir | --connect-timeout | --max-time | --noproxy) shift ;;
	-*) ;;
	*) url=$1 ;;
	esac
	shift
done
if [ -n "$probe" ]; then
	if [ -f "$FAKE/unreachable" ]; then printf 0.000000; exit 7; fi
	printf 0.012345
	exit 56
fi
[ "$proto" = "=https" ] || exit 99
case $url in https://*) ;; *) exit 99 ;; esac
[ -f "$FAKE/release/${url##*/}" ] || exit 22
cp "$FAKE/release/${url##*/}" "$out"`,
	"systemctl": `echo "systemctl $*" >>"$FAKE/calls"
unit=$FORGECLOUD_ROOT/etc/systemd/system/forgecloud-agent.service
status=$FORGECLOUD_ROOT/var/lib/forgecloud-agent/status.json
case $1 in
stop | reset-failed) [ -f "$unit" ] || exit 5 ;;
restart)
	[ -f "$unit" ] || exit 5
	version=$("$FORGECLOUD_ROOT/usr/local/bin/forgecloud-agent" version)
	! grep -qsx "$version" "$FAKE/restart_fails" || exit 1
	! grep -qsx "$version" "$FAKE/crashes" || exit 0
	state=connecting
	! grep -qsx "$version" "$FAKE/connects" || state=connected
	! grep -qsx "$version" "$FAKE/refused" || state=enrolment_required
	printf '{"state":"%s","server_id":"srv-1","agent_version":"%s","changed_at":"2026-12-24T00:00:00Z"}\n' \
		"$state" "$version" >"$status"
	;;
esac`,
	"apt-get": `echo "apt-get $*" >>"$FAKE/calls"
case "$*" in
install*docker-ce=*) cp "$FAKE/docker" "$FAKE/../bin/docker" ;;
esac`,
	"apparmor_parser": `echo "apparmor_parser $*" >>"$FAKE/calls"`,
	"dpkg":            `echo arm64`,
	"dpkg-query": `for package; do :; done
grep -qsx "$package" "$FAKE/packages" || exit 1
echo installed`,
}

const fakeDocker = `echo "docker $*" >>"$FAKE/calls"
[ "$DOCKER_HOST" = unix:///var/run/docker.sock ] || exit 99
case $1 in
info)
	[ ! -f "$FAKE/docker_down" ] || { echo "Cannot connect to the Docker daemon" >&2; exit 1; }
	case $3 in
	"{{.ServerVersion}}") cat "$FAKE/docker_version" ;;
	"{{json .SecurityOptions}}") cat "$FAKE/docker_security" ;;
	"{{.Swarm.LocalNodeState}}") cat "$FAKE/docker_swarm" ;;
	"{{with .FirewallBackend}}{{.Driver}}{{end}}")
		[ -f "$FAKE/docker_backend" ] || { echo "can't evaluate field FirewallBackend" >&2; exit 1; }
		cat "$FAKE/docker_backend" ;;
	*) exit 99 ;;
	esac
	;;
ps)
	list=$FAKE/published port=
	for arg; do
		case $arg in
		label=forgecloud.managed=true) list=$FAKE/managed ;;
		publish=*) port=${arg#publish=} ;;
		esac
	done
	! grep -qsx "$port" "$list" || echo 0123abcd
	;;
*) exit 99 ;;
esac`

// fakeAgent is the downloaded "binary" of a version.
func fakeAgent(version string) string {
	return `#!/bin/sh
echo "agent ` + version + ` $*" >>"$FAKE/calls"
case $1 in
version) echo ` + version + ` ;;
enroll)
	[ ! -f "$FAKE/enroll_fails" ] || { echo "forgecloud-agent: the enrolment token is unknown" >&2; exit 1; }
	while [ $# -gt 1 ]; do
		[ "$1" != --token-file ] || rm "$2"
		shift
	done
	printf 'identity from ` + version + `\n' >"$FORGECLOUD_ROOT/var/lib/forgecloud-agent/identity/identity.pem"
	;;
esac
`
}

// host is a pretend managed server.
type host struct {
	t                     *testing.T
	dash, root, bin, fake string
	tmp                   string
}

// newHost meets every requirement: Ubuntu 24.04 on arm64 with Docker 29.
func newHost(t *testing.T) *host {
	t.Helper()
	dash, err := exec.LookPath("dash")
	if err != nil {
		t.Skip("dash is not installed")
	}
	base := t.TempDir()
	h := &host{
		t: t, dash: dash,
		root: filepath.Join(base, "root"), bin: filepath.Join(base, "bin"),
		fake: filepath.Join(base, "fake"), tmp: filepath.Join(base, "tmp"),
	}
	for _, dir := range []string{
		"etc/systemd/system", "etc/apt/sources.list.d", "proc", "run/systemd/system", "var/lib", "usr/local/bin", "dev",
	} {
		h.mkdir(filepath.Join(h.root, dir))
	}
	h.mkdir(h.bin)
	h.mkdir(filepath.Join(h.fake, "release"))
	h.mkdir(h.tmp)

	for _, tool := range []string{"awk", "cat", "chmod", "cp", "grep", "install", "mkdir", "mktemp", "mv", "rm", "sed", "sha256sum", "stat"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not installed", tool)
		}
		if err := os.Symlink(path, filepath.Join(h.bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range fakes {
		h.write(filepath.Join(h.bin, name), "#!/bin/sh\n"+script+"\n", 0o755)
	}
	h.write(filepath.Join(h.fake, "docker"), "#!/bin/sh\n"+fakeDocker+"\n", 0o755)
	h.write(filepath.Join(h.bin, "docker"), "#!/bin/sh\n"+fakeDocker+"\n", 0o755)

	h.set("uid", "0")
	h.set("machine", "aarch64")
	h.set("docker_version", "29.1.2")
	h.set("docker_security", `["name=apparmor","name=seccomp,profile=builtin","name=cgroupns"]`)
	h.set("docker_swarm", "inactive")
	h.set("docker_backend", "iptables")
	h.put("etc/os-release", "PRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\nID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n", 0o644)
	h.put("proc/meminfo", "MemTotal:        8000000 kB\nMemFree:          100000 kB\n", 0o444)
	h.put("dev/tty", "", 0o600)
	return h
}

func (h *host) mkdir(dir string) {
	h.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) write(path, content string, mode os.FileMode) {
	h.t.Helper()
	_ = os.Remove(path)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		h.t.Fatal(err)
	}
}

// put writes a file of the server, set writes one that steers a fake.
func (h *host) put(path, content string, mode os.FileMode) {
	h.write(filepath.Join(h.root, path), content, mode)
}
func (h *host) set(name, content string) {
	h.write(filepath.Join(h.fake, name), content+"\n", 0o644)
}

func (h *host) remove(path string) {
	h.t.Helper()
	if err := os.RemoveAll(path); err != nil {
		h.t.Fatal(err)
	}
}

func (h *host) content(path string) string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.root, path))
	if errors.Is(err, fs.ErrNotExist) {
		return "<missing>"
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

func (h *host) mode(path string) os.FileMode {
	h.t.Helper()
	info, err := os.Stat(filepath.Join(h.root, path))
	if err != nil {
		h.t.Fatal(err)
	}
	return info.Mode().Perm()
}

// publish makes version the one the Control Plane serves and lets it connect.
func (h *host) publish(version string) {
	h.t.Helper()
	agent := fakeAgent(version)
	sum := sha256.Sum256([]byte(agent))
	for _, arch := range []string{"amd64", "arm64"} {
		name := "forgecloud-agent-linux-" + arch
		h.write(filepath.Join(h.fake, "release", name), agent, 0o644)
		h.write(filepath.Join(h.fake, "release", name+".sha256"), hex.EncodeToString(sum[:])+"  "+name+"\n", 0o644)
	}
	connects, _ := os.ReadFile(filepath.Join(h.fake, "connects"))
	h.write(filepath.Join(h.fake, "connects"), string(connects)+version+"\n", 0o644)
}

func (h *host) tokenFile(mode os.FileMode) string {
	h.t.Helper()
	path := filepath.Join(h.t.TempDir(), "token")
	h.write(path, token+"\n", mode)
	return path
}

// run runs agent.sh and checks what every run must hold: the token is neither
// printed nor passed on, and no temporary file is left.
func (h *host) run(args ...string) (int, string) {
	h.t.Helper()
	script, err := filepath.Abs("agent.sh")
	if err != nil {
		h.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.dash, append([]string{script}, args...)...)
	// DOCKER_HOST is wrong on purpose: the script must look at the local socket.
	cmd.Env = []string{
		"PATH=" + h.bin, "FORGECLOUD_ROOT=" + h.root, "FAKE=" + h.fake, "TMPDIR=" + h.tmp,
		"DOCKER_HOST=tcp://elsewhere.example:2375",
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) || ctx.Err() != nil {
		h.t.Fatalf("run: %v\n%s", err, out)
	}
	if strings.Contains(string(out), token) || strings.Contains(strings.Join(h.calls(), "\n"), token) {
		h.t.Errorf("the token leaked:\n%s\n%q", out, h.calls())
	}
	if left, _ := os.ReadDir(h.tmp); len(left) > 0 {
		h.t.Errorf("temporary files left: %v", left)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

// install runs the dashboard's command with a token file.
func (h *host) install(more ...string) (int, string) {
	h.t.Helper()
	return h.run(append([]string{"--server", address, "--ca-pin", pin, "--token-file", h.tokenFile(0o600)}, more...)...)
}

// installed returns a host running version 1.0.0.
func installed(t *testing.T) *host {
	t.Helper()
	h := newHost(t)
	h.publish("1.0.0")
	if code, out := h.install(); code != 0 {
		t.Fatalf("install exit %d:\n%s", code, out)
	}
	h.forgetCalls()
	return h
}

func (h *host) calls() []string {
	h.t.Helper()
	data, err := os.ReadFile(filepath.Join(h.fake, "calls"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (h *host) forgetCalls() { h.remove(filepath.Join(h.fake, "calls")) }

// callsOf returns the command lines starting with prefix.
func (h *host) callsOf(prefix string) []string {
	h.t.Helper()
	return slices.DeleteFunc(h.calls(), func(c string) bool { return !strings.HasPrefix(c, prefix) })
}

// changes lists the commands that could have changed the server or fetched
// something to install.
func (h *host) changes() []string {
	h.t.Helper()
	return slices.DeleteFunc(h.calls(), func(c string) bool {
		return !strings.HasPrefix(c, "systemctl ") && !strings.HasPrefix(c, "apt-get ") &&
			!strings.HasPrefix(c, "agent ") && !strings.Contains(c, "--proto ")
	})
}

// snapshot describes every file of the server but the terminal.
func (h *host) snapshot() map[string]string {
	h.t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(h.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(h.root, path)
		if err != nil || rel == "dev/tty" {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[rel] = info.Mode().String()
		if d.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[rel] += " " + string(data)
		}
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return files
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("output lacks %q:\n%s", w, out)
		}
	}
}

func listener(local, process string) string {
	return fmt.Sprintf("LISTEN 0 4096 %s 0.0.0.0:* users:((%q,pid=7,fd=3))", local, process)
}

func TestRefusalsChangeNothing(t *testing.T) {
	base := []string{"--server", address, "--ca-pin", pin}
	with := func(more ...string) []string { return append(slices.Clone(base), more...) }
	osRelease := func(id, version string) func(*host) {
		return func(h *host) { h.put("etc/os-release", "ID="+id+"\nVERSION_ID=\""+version+"\"\n", 0o644) }
	}
	set := func(name, value string) func(*host) { return func(h *host) { h.set(name, value) } }
	noDocker := func(h *host) { h.remove(filepath.Join(h.bin, "docker")) }

	tests := []struct {
		name  string
		setup func(*host)
		args  []string // the dashboard's command when nil
		code  int      // 1 when zero
		want  string
	}{
		{name: "token flag", args: with("--token", token), code: 2, want: "must not be given on the command line"},
		{name: "token flag with equals", args: with("--token=" + token), code: 2, want: "must not be given on the command line"},
		{name: "bare token", args: with(token), code: 2, want: "must not be given on the command line"},
		{name: "token as token file", args: with("--token-file", token), code: 2, want: "must not be given on the command line"},
		{name: "unknown option", args: with("--verbose"), code: 2, want: "unknown option --verbose"},
		{name: "stray argument", args: with("hunter2"), code: 2, want: "unexpected argument"},
		{name: "missing value", args: []string{"--server"}, code: 2, want: "--server needs a value"},
		{name: "no server", args: []string{"--ca-pin", pin}, code: 2, want: "--server and --ca-pin are required"},
		{name: "server without port", args: []string{"--server", "forge.example.com", "--ca-pin", pin}, code: 2, want: "must be host:port"},
		{name: "server with path", args: []string{"--server", "forge.example.com/x:7443", "--ca-pin", pin}, code: 2, want: "must be host:port"},
		{name: "IPv6 without brackets", args: []string{"--server", "2001:db8::1:7443", "--ca-pin", pin}, code: 2, want: "must be host:port"},
		{name: "port out of range", args: []string{"--server", "forge.example.com:70000", "--ca-pin", pin}, code: 2, want: "must be host:port"},
		{name: "bad pin", args: []string{"--server", address, "--ca-pin", "sha256:ABC"}, code: 2, want: "CA pin must be"},
		{name: "download over HTTP", args: with("--download-url", "http://forge.example.com/install"), code: 2, want: "must start with https://"},
		{name: "not root", setup: set("uid", "1000"), want: "must run as root"},
		{name: "Ubuntu 22.04", setup: osRelease("ubuntu", "22.04"), want: "this system is ubuntu 22.04"},
		{name: "Debian 12", setup: osRelease("debian", "12"), want: "this system is debian 12"},
		{name: "Fedora", setup: osRelease("fedora", "41"), want: "Ubuntu 24.04 or Debian 13 is required"},
		{name: "32-bit ARM", setup: set("machine", "armv7l"), want: "armv7l architecture is not supported"},
		{name: "no systemd", setup: func(h *host) { h.remove(filepath.Join(h.root, "run/systemd")) }, want: "systemd is not running"},
		{name: "no systemctl", setup: func(h *host) { h.remove(filepath.Join(h.bin, "systemctl")) }, want: "systemd is not running"},
		{name: "missing tools", setup: func(h *host) {
			h.remove(filepath.Join(h.bin, "ss"))
			h.remove(filepath.Join(h.bin, "sha256sum"))
		}, want: "missing: sha256sum ss"},
		{name: "too little memory", setup: func(h *host) { h.put("proc/meminfo", "MemTotal: 1000000 kB\n", 0o644) }, want: "At least 1800 MiB"},
		{name: "no terminal and no token file", setup: func(h *host) { h.remove(filepath.Join(h.root, "dev/tty")) }, want: "Use --token-file"},
		{name: "token file for others", args: with("--token-file", "PLACEHOLDER-0644"), want: "chmod 600"},
		{name: "token file missing", args: with("--token-file", "/nonexistent/token"), want: "does not exist or is empty"},
		{name: "Docker 27", setup: set("docker_version", "27.5.1"), want: "Docker Engine 27.5.1 is not supported"},
		{name: "Docker 30", setup: set("docker_version", "30.0.0"), want: "Docker Engine 30.0.0 is not supported"},
		{name: "Docker not running", setup: set("docker_down", ""), want: "Docker does not answer"},
		{name: "rootless Docker", setup: set("docker_security", `["name=seccomp,profile=builtin","name=rootless"]`), want: "rootless"},
		{name: "Swarm", setup: set("docker_swarm", "active"), want: "belongs to a Swarm (state: active)"},
		{name: "nftables", setup: set("docker_backend", "nftables+firewalld"), want: "needs the iptables backend"},
		{name: "nftables configured, not reported", setup: func(h *host) {
			h.remove(filepath.Join(h.fake, "docker_backend"))
			h.mkdir(filepath.Join(h.root, "etc/docker"))
			h.put("etc/docker/daemon.json", `{ "firewall-backend": "nftables" }`, 0o644)
		}, want: "needs the iptables backend"},
		{name: "Docker on TCP", setup: set("listeners", listener("0.0.0.0:2375", "dockerd")), want: "Docker listens on TCP port 2375"},
		{name: "Docker on TCP behind socket activation", setup: set("listeners",
			`LISTEN 0 4096 *:2376 *:* users:(("dockerd",pid=9,fd=3),("systemd",pid=1,fd=40))`), want: "Docker listens on TCP port 2376"},
		{name: "dockerd without docker", setup: func(h *host) {
			noDocker(h)
			h.write(filepath.Join(h.bin, "dockerd"), "#!/bin/sh\n", 0o755)
		}, want: "the docker command is not"},
		{name: "port 80 taken", setup: set("listeners", listener("0.0.0.0:80", "nginx")), want: "TCP port 80 is already in use by nginx"},
		{name: "port 443 taken by another container", setup: func(h *host) {
			h.set("listeners", listener("[::]:443", "docker-proxy"))
			h.set("published", "443")
		}, want: "TCP port 443 is already in use by a container that ForgeCloud did not create"},
		{name: "server unreachable", setup: set("unreachable", ""), want: "cannot open a TCP connection to " + address},
		{name: "no Docker and no terminal", setup: func(h *host) {
			noDocker(h)
			h.remove(filepath.Join(h.root, "dev/tty"))
		}, args: with("--token-file", "PLACEHOLDER-0600"), want: "Run again with --install-docker"},
		{name: "Docker declined", setup: func(h *host) {
			noDocker(h)
			h.put("dev/tty", "n\n", 0o600)
		}, want: "Docker Engine is required. Nothing was changed."},
		{name: "Docker prompt unanswered", setup: noDocker, want: "Docker Engine is required. Nothing was changed."},
		{name: "conflicting packages", setup: func(h *host) {
			noDocker(h)
			h.set("packages", "containerd\nrunc")
		}, args: with("--install-docker"), want: "conflict with these installed ones: containerd runc"},
		{name: "no Docker and port taken", setup: func(h *host) {
			noDocker(h)
			h.set("listeners", listener("0.0.0.0:80", "docker-proxy"))
			h.set("managed", "80")
		}, args: with("--install-docker"), want: "TCP port 80 is already in use"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			h.publish("1.0.0")
			if tt.setup != nil {
				tt.setup(h)
			}
			args := slices.Clone(tt.args)
			if args == nil {
				args = slices.Clone(base)
			}
			for i, arg := range args {
				switch arg {
				case "PLACEHOLDER-0600":
					args[i] = h.tokenFile(0o600)
				case "PLACEHOLDER-0644":
					args[i] = h.tokenFile(0o644)
				}
			}
			before := h.snapshot()
			code, out := h.run(args...)
			if want := max(tt.code, 1); code != want {
				t.Errorf("exit %d, want %d:\n%s", code, want, out)
			}
			contains(t, out, tt.want)
			if strings.Contains(out, "hunter2") {
				t.Errorf("an argument was echoed:\n%s", out)
			}
			if after := h.snapshot(); !maps.Equal(before, after) {
				t.Errorf("files changed:\nbefore %v\nafter  %v", before, after)
			}
			if c := h.changes(); len(c) > 0 {
				t.Errorf("commands that change the server ran: %q", c)
			}
		})
	}
}

func TestHelp(t *testing.T) {
	h := newHost(t)
	h.set("uid", "1000")
	code, out := h.run("--help")
	if code != 0 || len(h.calls()) != 0 {
		t.Errorf("exit %d, calls %q", code, h.calls())
	}
	contains(t, out, "Usage: sudo sh agent.sh", "--server", "--ca-pin", "--token-file", "--install-docker", "--reenroll", "--download-url")
}

func TestFreshInstall(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	file := h.tokenFile(0o600)
	code, out := h.run("--server", address, "--ca-pin", pin, "--token-file", file)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "forgecloud-agent 1.0.0 is installed and connected to "+address)

	for path, mode := range map[string]os.FileMode{
		binary: 0o755, envFile: 0o600, policy: 0o600, unitFile: 0o644,
		"etc/forgecloud-agent": 0o700, "var/lib/forgecloud-agent": 0o700,
		"var/lib/forgecloud-agent/identity": 0o700, "var/lib/forgecloud-agent/jobs": 0o700,
		"var/lib/forgecloud-agent/work": 0o700,
	} {
		if got := h.mode(path); got != mode {
			t.Errorf("%s has mode %o, want %o", path, got, mode)
		}
	}
	if h.content(binary) != fakeAgent("1.0.0") || h.content(binary+".previous") != "<missing>" {
		t.Error("the binary is not the published one, or a previous one appeared")
	}
	want := "FORGECLOUD_LOG_LEVEL=info\nFORGECLOUD_SERVER=" + address + "\nFORGECLOUD_CA_PIN=" + pin + "\n"
	if got := h.content(envFile); got != want {
		t.Errorf("agent.env:\n%s", got)
	}
	unit, err := os.ReadFile("forgecloud-agent.service")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.content(unitFile); got != string(unit) {
		t.Errorf("unit:\n%s", got)
	}

	profile, err := os.ReadFile("../images/apparmor/forgecloud-buildkit")
	if err != nil {
		t.Fatal(err)
	}
	const installedProfile = "etc/apparmor.d/forgecloud-buildkit"
	if got := h.content(installedProfile); got != string(profile) {
		t.Errorf("apparmor profile:\n%s", got)
	}
	if got := h.callsOf("apparmor_parser "); !slices.Equal(got, []string{"apparmor_parser -r " + filepath.Join(h.root, installedProfile)}) {
		t.Errorf("apparmor calls %q", got)
	}

	// The defaults of internal/agent/policy.
	var got map[string]any
	if err := json.Unmarshal([]byte(h.content(policy)), &got); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(got) != "map[allowed_git_hosts:[] application_dns:[1.1.1.1 9.9.9.9] max_build_seconds:1200 max_cpu_millis:0 max_memory_mb:0]" {
		t.Errorf("policy %v", got)
	}

	downloads := h.callsOf("curl -q -fsSL")
	for i, name := range []string{"forgecloud-agent-linux-arm64", "forgecloud-agent-linux-arm64.sha256"} {
		if len(downloads) != 2 || !strings.HasSuffix(downloads[i], " https://forge.example.com/install/"+name) ||
			!strings.Contains(downloads[i], "--proto =https --proto-redir =https") {
			t.Errorf("downloads %q", downloads)
			break
		}
	}
	agent := []string{
		"agent 1.0.0 version",
		"agent 1.0.0 enroll --server " + address + " --ca-pin " + pin + " --token-file " + file,
		"agent 1.0.0 version", // asked by the fake systemctl
	}
	if got := h.callsOf("agent "); !slices.Equal(got, agent) {
		t.Errorf("agent calls %q", got)
	}
	systemctl := []string{
		"systemctl daemon-reload",
		"systemctl enable forgecloud-agent.service",
		"systemctl stop forgecloud-agent.service",
		"systemctl reset-failed forgecloud-agent.service",
		"systemctl restart forgecloud-agent.service",
	}
	if got := h.callsOf("systemctl "); !slices.Equal(got, systemctl) {
		t.Errorf("systemctl calls %q", got)
	}
}

func TestInstallAsksTheAgentToPromptOnAMD64(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	h.set("machine", "x86_64")
	h.put("etc/os-release", "ID=debian\nVERSION_ID=\"13\"\nVERSION_CODENAME=trixie\n", 0o644)
	code, out := h.run("--server="+address, "--ca-pin="+pin)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := h.callsOf("agent 1.0.0 enroll"); !slices.Equal(got, []string{"agent 1.0.0 enroll --server " + address + " --ca-pin " + pin}) {
		t.Errorf("enrol calls %q", got)
	}
	if got := h.callsOf("curl -q -fsSL"); len(got) != 2 || !strings.HasSuffix(got[0], "/forgecloud-agent-linux-amd64") {
		t.Errorf("downloads %q", got)
	}
}

func TestRerunKeepsIdentityAndPolicy(t *testing.T) {
	t.Parallel()
	h := installed(t)
	h.put(policy, `{"max_memory_mb": 512}`, 0o644)
	h.put(envFile, "# tuned\nFORGECLOUD_LOG_LEVEL=debug\nFORGECLOUD_SERVER=\""+address+"\"\nFORGECLOUD_CA_PIN="+pin+"\n", 0o600)
	h.remove(filepath.Join(h.root, "dev/tty")) // no prompt is needed
	h.publish("1.1.0")

	code, out := h.run()
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "forgecloud-agent 1.1.0 is installed and connected to "+address)
	if got := h.callsOf("agent 1.1.0 enroll"); len(got) != 0 {
		t.Errorf("enrolled again: %q", got)
	}
	if h.content(identity) != "identity from 1.0.0\n" {
		t.Errorf("identity %q", h.content(identity))
	}
	if h.content(policy) != `{"max_memory_mb": 512}` || h.mode(policy) != 0o600 {
		t.Errorf("policy %q, mode %o", h.content(policy), h.mode(policy))
	}
	want := "# tuned\nFORGECLOUD_LOG_LEVEL=debug\nFORGECLOUD_SERVER=" + address + "\nFORGECLOUD_CA_PIN=" + pin + "\n"
	if got := h.content(envFile); got != want {
		t.Errorf("agent.env:\n%s", got)
	}
	if h.content(binary) != fakeAgent("1.1.0") || h.content(binary+".previous") != fakeAgent("1.0.0") {
		t.Error("the upgrade did not keep the old binary as .previous")
	}

	// Running the same version again repairs, and keeps the older binary.
	h.remove(filepath.Join(h.root, unitFile))
	file := h.tokenFile(0o600)
	code, out = h.run("--token-file", file)
	if code != 0 {
		t.Fatalf("repair exit %d:\n%s", code, out)
	}
	contains(t, out, "--token-file is not used")
	if h.content(binary+".previous") != fakeAgent("1.0.0") || h.content(unitFile) == "<missing>" {
		t.Error("the repair lost .previous or did not restore the unit")
	}
	if _, err := os.Stat(file); err != nil {
		t.Errorf("an unused token file was touched: %v", err)
	}
}

func TestReenroll(t *testing.T) {
	t.Parallel()
	h := installed(t)
	other := "sha256:" + strings.Repeat("ab", 32)
	code, out := h.run("--ca-pin", other)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "the CA pin differs")

	file := h.tokenFile(0o400)
	code, out = h.run("--reenroll", "--token-file", file)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	want := "agent 1.0.0 enroll --server " + address + " --ca-pin " + other + " --token-file " + file + " --force"
	if got := h.callsOf("agent 1.0.0 enroll"); !slices.Equal(got, []string{want}) {
		t.Errorf("enrol calls %q", got)
	}
}

func TestBadChecksumIsRefused(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*host){
		"changed binary": func(h *host) {
			h.write(filepath.Join(h.fake, "release", "forgecloud-agent-linux-arm64"), fakeAgent("6.6.6"), 0o644)
		},
		"not a checksum": func(h *host) {
			h.write(filepath.Join(h.fake, "release", "forgecloud-agent-linux-arm64.sha256"), "<html>not found</html>\n", 0o644)
		},
		"nothing published": func(h *host) { h.remove(filepath.Join(h.fake, "release")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, start := range []func(*testing.T) *host{
				func(t *testing.T) *host { h := newHost(t); h.publish("1.0.0"); return h },
				installed,
			} {
				h := start(t)
				spoil(h)
				before := h.snapshot()
				code, out := h.install()
				if code != 1 {
					t.Errorf("exit %d:\n%s", code, out)
				}
				if !strings.Contains(out, "checksum") && !strings.Contains(out, "cannot download") {
					t.Errorf("unclear message:\n%s", out)
				}
				if !maps.Equal(before, h.snapshot()) {
					t.Errorf("files changed: %v", h.snapshot())
				}
				if got := append(h.callsOf("systemctl "), h.callsOf("agent ")...); len(got) > 0 {
					t.Errorf("ran %q", got)
				}
			}
		})
	}
}

func TestFailedUpgradeIsRolledBack(t *testing.T) {
	const oldUnit = "# the unit of 1.0.0\n"
	for name, broken := range map[string]func(*host){
		// The status of the old agent still says connected: it must not count.
		"crashes before reporting": func(h *host) { h.set("crashes", "1.1.0") },
		"never connects":           func(h *host) { h.set("connects", "1.0.0") },
		"does not start":           func(h *host) { h.set("restart_fails", "1.1.0") },
		"loses the identity":       func(h *host) { h.set("refused", "1.1.0") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := installed(t)
			h.put(unitFile, oldUnit, 0o644)
			env := h.content(envFile)
			h.publish("1.1.0")
			broken(h)

			code, out := h.run("--server", "new.example.com:7443")
			if code != 1 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			contains(t, out, "restoring the previous one", "the upgrade to 1.1.0 failed and the previous version is connected again")
			if h.content(binary) != fakeAgent("1.0.0") || h.mode(binary) != 0o755 {
				t.Errorf("binary %q", h.content(binary))
			}
			if h.content(unitFile) != oldUnit || h.content(envFile) != env {
				t.Errorf("unit %q, agent.env %q", h.content(unitFile), h.content(envFile))
			}
			if got := h.callsOf("systemctl restart"); len(got) != 2 {
				t.Errorf("restarts %q", got)
			}
			contains(t, h.content("var/lib/forgecloud-agent/status.json"), `"state":"connected"`, `"agent_version":"1.0.0"`)
		})
	}
}

func TestUpgradeWhileTheControlPlaneIsDown(t *testing.T) {
	t.Parallel()
	h := installed(t)
	h.publish("1.1.0")
	h.set("connects", "none")
	code, out := h.run()
	if code != 1 || h.content(binary) != fakeAgent("1.0.0") {
		t.Fatalf("exit %d, binary %q:\n%s", code, h.content(binary), out)
	}
	contains(t, out, "has not connected either", "journalctl")
}

func TestFreshInstallThatDoesNotConnect(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	h.set("connects", "none")
	code, out := h.install()
	if code != 1 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "the agent is installed, but it did not connect to "+address+" within 60 s")
	if n := len(h.callsOf("sleep 1")); n != 60 {
		t.Errorf("waited %d times", n)
	}
	if h.content(binary) != fakeAgent("1.0.0") {
		t.Error("the agent must stay, to keep trying")
	}

	h.forgetCalls()
	h.set("refused", "1.0.0")
	code, out = h.run()
	if code != 1 || len(h.callsOf("sleep")) != 0 {
		t.Errorf("exit %d, %d waits", code, len(h.callsOf("sleep")))
	}
	contains(t, out, "--reenroll")
}

func TestEnrolmentFailure(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	h.set("enroll_fails", "")
	code, out := h.install()
	if code != 1 || len(h.callsOf("systemctl ")) != 0 {
		t.Fatalf("exit %d, %q:\n%s", code, h.callsOf("systemctl "), out)
	}
	contains(t, out, "enrolment failed", "the enrolment token is unknown")

	// Running it again needs no flags.
	h.remove(filepath.Join(h.fake, "enroll_fails"))
	if code, out := h.run(); code != 0 {
		t.Fatalf("retry exit %d:\n%s", code, out)
	}

	// A failed re-enrolment during an upgrade leaves the old agent in place.
	env := h.content(envFile)
	h.publish("1.1.0")
	h.set("enroll_fails", "")
	code, out = h.run("--reenroll", "--server", "new.example.com:7443")
	if code != 1 || h.content(binary) != fakeAgent("1.0.0") || h.content(envFile) != env {
		t.Errorf("exit %d, binary %q, agent.env %q:\n%s", code, h.content(binary), h.content(envFile), out)
	}
}

func TestIPv6ServerAndDownloadURL(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	const v6 = "[2001:db8::1]:7443"
	code, out := h.run("--server", v6, "--ca-pin", pin)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	downloads := h.callsOf("curl -q -fsSL")
	if len(downloads) != 2 || !strings.HasSuffix(downloads[0], " https://[2001:db8::1]/install/forgecloud-agent-linux-arm64") {
		t.Errorf("downloads %q", downloads)
	}
	if got := h.callsOf("curl -q -s"); len(got) != 1 || !strings.HasSuffix(got[0], " http://"+v6+"/") {
		t.Errorf("probe %q", got)
	}
	contains(t, h.content(envFile), "FORGECLOUD_SERVER="+v6+"\n")

	h.forgetCalls()
	code, out = h.run("--download-url", "https://mirror.example.com:8443/files/")
	if code != 0 {
		t.Fatalf("rerun exit %d:\n%s", code, out)
	}
	downloads = h.callsOf("curl -q -fsSL")
	if len(downloads) != 2 || !strings.HasSuffix(downloads[0], " https://mirror.example.com:8443/files/forgecloud-agent-linux-arm64") {
		t.Errorf("downloads %q", downloads)
	}
}

func TestPortsHeldByForgeCloud(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	h.publish("1.0.0")
	h.set("listeners", listener("0.0.0.0:80", "docker-proxy")+"\n"+listener("[::]:443", "dockerd"))
	h.set("managed", "80\n443")
	h.set("published", "80\n443") // without the userland proxy dockerd holds them
	h.put("proc/meminfo", "MemTotal: 1843200 kB\n", 0o644)
	code, out := h.install()
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	contains(t, out, "warning: this server has 1800 MiB of memory")
}

func TestInstallsDocker(t *testing.T) {
	for name, tt := range map[string]struct {
		tty  string
		args []string
	}{
		"flag":   {args: []string{"--install-docker"}},
		"answer": {tty: "y\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHost(t)
			h.publish("1.0.0")
			h.remove(filepath.Join(h.bin, "docker"))
			h.put("dev/tty", tt.tty, 0o600)
			h.write(filepath.Join(h.fake, "release", "gpg"), "docker signing key\n", 0o644)
			code, out := h.install(tt.args...)
			if code != 0 {
				t.Fatalf("exit %d:\n%s", code, out)
			}
			apt := []string{
				"apt-get update",
				"apt-get install -y --no-remove ca-certificates curl",
				"apt-get update",
				"apt-get install -y --no-remove docker-ce=5:29.* docker-ce-cli=5:29.* containerd.io",
			}
			if got := h.callsOf("apt-get "); !slices.Equal(got, apt) {
				t.Errorf("apt-get calls %q", got)
			}
			if got := h.callsOf("systemctl enable --now"); !slices.Equal(got, []string{"systemctl enable --now docker"}) {
				t.Errorf("systemctl calls %q", got)
			}
			sources := "Types: deb\nURIs: https://download.docker.com/linux/ubuntu\nSuites: noble\n" +
				"Components: stable\nArchitectures: arm64\nSigned-By: /etc/apt/keyrings/docker.asc\n"
			if got := h.content("etc/apt/sources.list.d/docker.sources"); got != sources {
				t.Errorf("sources:\n%s", got)
			}
			if h.content("etc/apt/keyrings/docker.asc") != "docker signing key\n" {
				t.Error("no signing key")
			}
			if got := h.callsOf("docker info"); len(got) == 0 {
				t.Error("the new Engine was not checked")
			}
		})
	}
}

// The installed unit comes from a heredoc, so it must equal the unit file.
func TestUnitFileEqualsHeredoc(t *testing.T) {
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	script, unit := read("agent.sh"), read("forgecloud-agent.service")
	_, heredoc, found := strings.Cut(script, "<<'UNIT'\n")
	heredoc, _, closed := strings.Cut(heredoc, "\nUNIT\n")
	if !found || !closed || heredoc+"\n" != unit {
		t.Fatalf("the heredoc and forgecloud-agent.service differ:\n%s", heredoc)
	}

	// The exit status and the files the agent's command line uses.
	cli := read("../../cmd/forgecloud-agent/main.go")
	status := regexp.MustCompile(`exitEnrolmentRequired = (\d+)`).FindStringSubmatch(cli)
	if status == nil || !strings.Contains(unit, "\nRestartPreventExitStatus="+status[1]+"\n") {
		t.Errorf("the unit does not stop restarting on the agent's exit status %v", status)
	}
	for _, path := range []string{"/etc/forgecloud-agent", "/var/lib/forgecloud-agent", "/usr/local/bin/forgecloud-agent"} {
		if !strings.Contains(cli, `"`+path+`"`) || !strings.Contains(script, "=$ROOT"+path+"\n") {
			t.Errorf("the agent and the installer disagree on %s", path)
		}
	}
	for _, line := range []string{
		"ExecStart=/usr/local/bin/forgecloud-agent run", "Restart=always", "NoNewPrivileges=true", "ProtectSystem=strict",
		"StateDirectory=forgecloud-agent", "ProtectHome=true", "PrivateTmp=true", "UMask=0077",
	} {
		if !strings.Contains(unit, "\n"+line+"\n") {
			t.Errorf("the unit lacks %s", line)
		}
	}
}

// build-agent.sh is run with a fake go command, and what it produces is then
// installed, so that the names and checksum files fit the installer.
func TestBuildOutputInstalls(t *testing.T) {
	t.Parallel()
	h := newHost(t)
	out := filepath.Join(t.TempDir(), "install")
	goLog := filepath.Join(h.fake, "go-calls")
	h.write(filepath.Join(h.fake, "go"), `#!/bin/sh
echo "$CGO_ENABLED $GOOS $GOARCH $*" >>"$FAKE/go-calls"
while [ $# -gt 0 ]; do
	[ "$1" != -o ] || cp "$FAKE/built" "$2"
	shift
done
`, 0o755)
	h.write(filepath.Join(h.fake, "built"), fakeAgent("9.9.9"), 0o755)
	h.set("connects", "9.9.9")

	cmd := exec.Command(h.dash, "build-agent.sh", out, "9.9.9")
	cmd.Env = append(os.Environ(), "GO="+filepath.Join(h.fake, "go"), "FAKE="+h.fake)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, output)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	want := []string{
		"forgecloud-agent-linux-amd64", "forgecloud-agent-linux-amd64.sha256",
		"forgecloud-agent-linux-arm64", "forgecloud-agent-linux-arm64.sha256",
	}
	if !slices.Equal(names, want) {
		t.Fatalf("files %q", names)
	}
	calls, err := os.ReadFile(goLog)
	if err != nil {
		t.Fatal(err)
	}
	for _, arch := range []string{"amd64", "arm64"} {
		contains(t, string(calls), "0 linux "+arch+" build -trimpath -ldflags -s -w -X github.com/coxess/forgecloud/internal/shared/version.Version=9.9.9 -o ")
	}

	h.remove(filepath.Join(h.fake, "release"))
	if err := os.Rename(out, filepath.Join(h.fake, "release")); err != nil {
		t.Fatal(err)
	}
	if code, output := h.install(); code != 0 {
		t.Fatalf("install exit %d:\n%s", code, output)
	}
}
