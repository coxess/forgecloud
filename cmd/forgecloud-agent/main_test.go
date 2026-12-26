package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	"github.com/coxess/forgecloud/internal/agent/connection"
	"github.com/coxess/forgecloud/internal/shared/version"
)

const within = 10 * time.Second

// output is safe to read while the agent writes.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// testApp runs with every file below a temporary root.
func testApp(t *testing.T) (*app, *output, *output) {
	t.Helper()
	stdout, stderr := &output{}, &output{}
	a := newApp()
	a.stdout, a.stderr = stdout, stderr
	a.root = t.TempDir()
	a.getenv = func(string) string { return "" }
	a.terminal = func() (*os.File, error) { return nil, errors.New("no terminal in tests") }
	a.system = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not in tests") }
	a.euid = func() int { return 0 }
	a.docker = filepath.Join(a.root, "no-docker.sock")
	a.timings = connection.Timings{
		Heartbeat: 50 * time.Millisecond, BackoffMin: 10 * time.Millisecond, BackoffMax: 100 * time.Millisecond,
	}
	return a, stdout, stderr
}

func exit(t *testing.T, a *app, args ...string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	return a.main(ctx, args)
}

func tokenFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func enrollArgs(cp *agenttest.ControlPlane, more ...string) []string {
	return append([]string{"enroll", "--server", cp.Addr, "--ca-pin", cp.Pin}, more...)
}

func readStatus(t *testing.T, a *app) connection.Status {
	t.Helper()
	data, err := os.ReadFile(a.path(statusPath))
	if errors.Is(err, os.ErrNotExist) {
		return connection.Status{}
	}
	if err != nil {
		t.Fatal(err)
	}
	var s connection.Status
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("status %q: %v", data, err)
	}
	return s
}

func waitStatus(t *testing.T, a *app, want connection.State) connection.Status {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if s := readStatus(t, a); s.State == want {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("status %+v, want %s", readStatus(t, a), want)
	return connection.Status{}
}

func TestEnrollAndRun(t *testing.T) {
	cp := agenttest.New(t)
	a, stdout, stderr := testApp(t)
	token := cp.AddToken("srv-1")
	file := tokenFile(t, token+"\n", 0o600)
	if code := exit(t, a, enrollArgs(cp, "--token-file", file)...); code != 0 {
		t.Fatalf("enroll exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout.String(), "Enrolled as server srv-1.") {
		t.Errorf("output %q", stdout)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("the used token file is still there")
	}
	env, err := os.ReadFile(a.path(envPath))
	if err != nil || string(env) != "FORGECLOUD_SERVER="+cp.Addr+"\nFORGECLOUD_CA_PIN="+cp.Pin+"\n" {
		t.Errorf("agent.env %q, %v", env, err)
	}
	info := cp.Enrolments()[0].GetAgent()
	if info.GetAgentVersion() != version.Version || info.GetHostname() == "" {
		t.Errorf("enrolment info %v", info)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan int)
	go func() { done <- a.main(ctx, []string{"run"}) }()
	session := cp.Accept(t, within)
	if session.ServerID != "srv-1" {
		t.Errorf("server %q", session.ServerID)
	}
	status := waitStatus(t, a, connection.StateConnected)
	if status.ServerID != "srv-1" || status.AgentVersion != version.Version || status.ChangedAt.IsZero() {
		t.Errorf("status %+v", status)
	}
	msg := <-session.Messages
	if beat := msg.GetHeartbeat(); beat == nil || beat.GetDockerAvailable() || beat.GetHost().GetDiskTotalBytes() == 0 {
		t.Errorf("heartbeat %v", msg)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("run exit %d: %s", code, stderr)
		}
	case <-time.After(within):
		t.Fatal("run did not stop")
	}
	waitStatus(t, a, connection.StateStopped)
	if log := stderr.String(); !strings.Contains(log, `"msg":"agent starting"`) || strings.Contains(log, token) {
		t.Errorf("log %s", log)
	}

	// The identity is kept unless forced.
	file = tokenFile(t, cp.AddToken("srv-1"), 0o600)
	if code := exit(t, a, "enroll", "--token-file", file); code != exitFailure {
		t.Errorf("enroll again: exit %d", code)
	}
	if !strings.Contains(stderr.String(), "already enrolled as server srv-1") {
		t.Errorf("stderr %s", stderr)
	}
	// Server and pin now come from agent.env.
	if code := exit(t, a, "enroll", "--token-file", file, "--force"); code != 0 {
		t.Errorf("forced enrolment: exit %d: %s", code, stderr)
	}
}

func TestRunStopsWhenRevoked(t *testing.T) {
	cp := agenttest.New(t)
	a, _, stderr := testApp(t)
	if code := exit(t, a, enrollArgs(cp, "--token-file", tokenFile(t, cp.AddToken("srv-1"), 0o600))...); code != 0 {
		t.Fatal(stderr)
	}
	cp.Revoke("srv-1")
	if code := exit(t, a, "run"); code != exitEnrolmentRequired {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if s := readStatus(t, a); s.State != connection.StateEnrolmentRequired {
		t.Errorf("status %+v", s)
	}
	if !strings.Contains(stderr.String(), "--reenroll") {
		t.Errorf("no advice: %s", stderr)
	}
}

func TestRunRefusesBadConfiguration(t *testing.T) {
	a, _, stderr := testApp(t)
	if code := exit(t, a, "run"); code != exitFailure || !strings.Contains(stderr.String(), "enrol this server first") {
		t.Errorf("without agent.env: %d %s", code, stderr)
	}
	a.getenv = func(k string) string { return map[string]string{envServer: "127.0.0.1:7443"}[k] }
	write(t, a.path(policyPath), `{"max_memroy_mb": 1}`)
	if code := exit(t, a, "run"); code != exitFailure || !strings.Contains(stderr.String(), "unknown field") {
		t.Errorf("bad policy: %d %s", code, stderr)
	}
}

func TestRunWithoutIdentity(t *testing.T) {
	a, _, stderr := testApp(t)
	write(t, a.path(envPath), "FORGECLOUD_SERVER=127.0.0.1:7443\n")
	if code := exit(t, a, "run"); code != exitEnrolmentRequired {
		t.Errorf("exit %d: %s", code, stderr)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestEnrollRefusals(t *testing.T) {
	cp := agenttest.New(t)
	token := cp.AddToken("srv-1")
	good := func(t *testing.T) string { return tokenFile(t, token, 0o600) }
	tests := []struct {
		name string
		args func(t *testing.T) []string
		code int
		want string
	}{
		{"no server", func(t *testing.T) []string { return []string{"enroll", "--token-file", good(t)} }, exitUsage, "required"},
		{"bad address", func(t *testing.T) []string {
			return []string{"enroll", "--server", "host", "--ca-pin", cp.Pin, "--token-file", good(t)}
		}, exitFailure, "host:port"},
		{"bad pin", func(t *testing.T) []string {
			return []string{"enroll", "--server", cp.Addr, "--ca-pin", "sha256:12", "--token-file", good(t)}
		}, exitFailure, "CA pin"},
		{"token as argument", func(*testing.T) []string { return enrollArgs(cp, "--token", token) }, exitUsage, "-token"},
		{"token as positional argument", func(*testing.T) []string { return enrollArgs(cp, token) }, exitUsage, "no arguments"},
		{"token as token file", func(*testing.T) []string { return enrollArgs(cp, "--token-file", token) }, exitUsage, "never the token"},
		{"readable token file", func(t *testing.T) []string {
			return enrollArgs(cp, "--token-file", tokenFile(t, token, 0o644))
		}, exitFailure, "no access for group or others"},
		{"not a token", func(t *testing.T) []string {
			return enrollArgs(cp, "--token-file", tokenFile(t, "password123", 0o600))
		}, exitFailure, "does not hold an enrolment token"},
		{"no terminal", func(*testing.T) []string { return enrollArgs(cp) }, exitFailure, "use --token-file"},
		{"refused token", func(t *testing.T) []string {
			return enrollArgs(cp, "--token-file", tokenFile(t, "fce_"+strings.Repeat("x", 43), 0o600))
		}, exitFailure, "create a new one in the dashboard"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, stdout, stderr := testApp(t)
			if code := exit(t, a, tt.args(t)...); code != tt.code {
				t.Errorf("exit %d, want %d: %s", code, tt.code, stderr)
			}
			if !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("stderr %q lacks %q", stderr, tt.want)
			}
			if strings.Contains(stderr.String()+stdout.String(), token) {
				t.Error("the token was printed")
			}
			if _, err := os.Stat(a.path(identityDir + "/identity.pem")); !os.IsNotExist(err) {
				t.Error("an identity was written")
			}
		})
	}
	if n := len(cp.Enrolments()); n != 0 {
		t.Errorf("%d enrolments", n)
	}
}

// pty returns the two ends of a new pseudo-terminal.
func pty(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals: %v", err)
	}
	t.Cleanup(func() { master.Close() })
	var unlock, number int32
	ioctl(t, master, syscall.TIOCSPTLCK, &unlock)
	ioctl(t, master, syscall.TIOCGPTN, &number)
	slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(int(number)), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("open terminal: %v", err)
	}
	t.Cleanup(func() { slave.Close() })
	return master, slave
}

func TestEnrollPromptsOnTheTerminal(t *testing.T) {
	cp := agenttest.New(t)
	a, _, stderr := testApp(t)
	master, slave := pty(t)
	a.terminal = func() (*os.File, error) { return os.OpenFile(slave.Name(), os.O_RDWR|syscall.O_NOCTTY, 0) }
	before := echo(t, slave)

	var shown output
	go func() {
		buf := make([]byte, 256)
		for {
			n, err := master.Read(buf)
			_, _ = shown.Write(buf[:n])
			if err != nil {
				return
			}
		}
	}()
	token := cp.AddToken("srv-1")
	done := make(chan int)
	go func() { done <- exit(t, a, enrollArgs(cp)...) }()
	for i, line := range []string{"wrong\n", "  " + token + "  \n"} {
		// Not the current count plus one: the next prompt may already be there.
		want := i + 1
		deadline := time.Now().Add(within)
		for strings.Count(shown.String(), "Enrolment token:") < want && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := master.WriteString(line); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
	case <-time.After(within):
		t.Fatalf("enroll did not finish, terminal showed %q", shown.String())
	}
	if !strings.Contains(shown.String(), "not an enrolment token") {
		t.Errorf("terminal showed %q", shown.String())
	}
	if strings.Contains(shown.String(), token) || strings.Contains(shown.String(), "wrong") {
		t.Errorf("the input was echoed: %q", shown.String())
	}
	if after := echo(t, slave); after != before {
		t.Errorf("echo %v, was %v", after, before)
	}
}

// A signal at the prompt must not leave the terminal silent.
func TestPromptRestoresTheTerminalWhenInterrupted(t *testing.T) {
	_, slave := pty(t)
	before := echo(t, slave)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := readHidden(ctx, slave, "Token: "); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v", err)
	}
	if after := echo(t, slave); after != before || !after {
		t.Errorf("echo %v, was %v", after, before)
	}
}

func TestPromptNeedsATerminal(t *testing.T) {
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := readHidden(t.Context(), file, "Token: "); err == nil {
		t.Error("accepted /dev/null")
	}
}

func echo(t *testing.T, f *os.File) bool {
	t.Helper()
	state, err := termios(f.Fd(), syscall.TCGETS, nil)
	if err != nil {
		t.Fatal(err)
	}
	return state.Lflag&syscall.ECHO != 0
}

func TestUninstall(t *testing.T) {
	install := func(t *testing.T) (*app, *output, *output, *[]string) {
		a, stdout, stderr := testApp(t)
		var calls []string
		a.system = func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, name+" "+strings.Join(args, " "))
			return nil, nil
		}
		for _, path := range []string{
			envPath, policyPath, identityDir + "/identity.pem", jobsDir + "/job.json", statusPath,
			stateDir + "/work/x", binaryPath, binaryPath + ".previous", unitPath,
		} {
			write(t, a.path(path), "x")
		}
		return a, stdout, stderr, &calls
	}
	exists := func(a *app, path string) bool {
		_, err := os.Stat(a.path(path))
		return err == nil
	}

	t.Run("removes the agent and keeps the policy", func(t *testing.T) {
		a, stdout, stderr, calls := install(t)
		if code := exit(t, a, "uninstall", "--remove-workloads"); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		want := []string{"systemctl disable --now " + unitName, "systemctl daemon-reload"}
		if !slices.Equal(*calls, want) {
			t.Errorf("calls %q", *calls)
		}
		for _, path := range []string{envPath, identityDir, stateDir, binaryPath, binaryPath + ".previous", unitPath} {
			if exists(a, path) {
				t.Errorf("%s was kept", path)
			}
		}
		if !exists(a, policyPath) {
			t.Error("the policy was removed")
		}
		if !strings.Contains(stdout.String(), "none were removed") {
			t.Errorf("output %s", stdout)
		}
		// Running it again is harmless.
		*calls = nil
		if code := exit(t, a, "uninstall"); code != 0 || len(*calls) != 0 {
			t.Errorf("second run: %d %q %s", code, *calls, stderr)
		}
	})
	t.Run("removes nothing if the service does not stop", func(t *testing.T) {
		a, _, stderr, _ := install(t)
		a.system = func(context.Context, string, ...string) ([]byte, error) {
			return []byte("Failed to stop"), errors.New("exit status 1")
		}
		if code := exit(t, a, "uninstall"); code != exitFailure || !strings.Contains(stderr.String(), "Failed to stop") {
			t.Errorf("exit %d: %s", code, stderr)
		}
		if !exists(a, binaryPath) || !exists(a, identityDir+"/identity.pem") {
			t.Error("files were removed")
		}
	})
	t.Run("needs root", func(t *testing.T) {
		a, _, _, calls := install(t)
		a.euid = func() int { return 1000 }
		if code := exit(t, a, "uninstall"); code != exitFailure || len(*calls) != 0 || !exists(a, binaryPath) {
			t.Error("uninstalled without root")
		}
	})
	t.Run("volumes need both flags", func(t *testing.T) {
		a, _, _, calls := install(t)
		if code := exit(t, a, "uninstall", "--remove-volumes"); code != exitUsage || len(*calls) != 0 {
			t.Errorf("exit %d", code)
		}
	})
}

func TestUsage(t *testing.T) {
	tests := []struct {
		args []string
		code int
	}{
		{nil, exitUsage},
		{[]string{"help"}, 0},
		{[]string{"version"}, 0},
		{[]string{"run", "-h"}, 0},
		{[]string{"serve"}, exitUsage},
		{[]string{"run", "--fast"}, exitUsage},
		{[]string{"run", "now"}, exitUsage},
	}
	for _, tt := range tests {
		a, stdout, stderr := testApp(t)
		if code := exit(t, a, tt.args...); code != tt.code {
			t.Errorf("%v: exit %d: %s", tt.args, code, stderr)
		}
		if len(tt.args) == 1 && tt.args[0] == "version" && stdout.String() != version.Version+"\n" {
			t.Errorf("version %q", stdout)
		}
	}
}

func TestSettings(t *testing.T) {
	a, _, _ := testApp(t)
	write(t, a.path(envPath), "# comment\nFORGECLOUD_LOG_LEVEL='debug'\nFORGECLOUD_SERVER=old:1\nnonsense\nFORGECLOUD_SERVER=old:2\n")
	s, err := a.settings()
	if err != nil || s.server != "old:2" || s.logLevel != "debug" {
		t.Fatalf("%+v, %v", s, err)
	}
	a.getenv = func(k string) string { return map[string]string{envLogLevel: "warn"}[k] }
	if s, _ = a.settings(); s.logLevel != "warn" {
		t.Errorf("the environment does not override the file: %+v", s)
	}
	if err := a.saveSettings("new:3", "sha256:abc"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(a.path(envPath))
	want := "# comment\nFORGECLOUD_LOG_LEVEL='debug'\nFORGECLOUD_SERVER=new:3\nnonsense\nFORGECLOUD_CA_PIN=sha256:abc\n"
	if err != nil || string(data) != want {
		t.Errorf("%q, %v", data, err)
	}
	info, err := os.Stat(a.path(envPath))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, %v", info.Mode(), err)
	}
}
