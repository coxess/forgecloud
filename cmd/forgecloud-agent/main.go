// Command forgecloud-agent runs on each managed server. It opens one outbound
// connection to the Control Plane and listens on no network port. See
// docs/02-architecture/remote-agent.md.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/coxess/forgecloud/internal/agent/connection"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// The agent's files. deploy/install/agent.sh creates the same ones.
const (
	configDir   = "/etc/forgecloud-agent"
	envPath     = configDir + "/agent.env"
	policyPath  = configDir + "/policy.json"
	stateDir    = "/var/lib/forgecloud-agent"
	identityDir = stateDir + "/identity"
	jobsDir     = stateDir + "/jobs"
	statusPath  = stateDir + "/status.json"
	binaryPath  = "/usr/local/bin/forgecloud-agent"
	unitName    = "forgecloud-agent.service"
	unitPath    = "/etc/systemd/system/" + unitName
)

const (
	exitFailure = 1
	exitUsage   = 2
	// exitEnrolmentRequired is in RestartPreventExitStatus of the unit, so that
	// systemd does not restart an agent the Control Plane refuses.
	exitEnrolmentRequired = 78
)

const usage = `Usage:
  forgecloud-agent enroll [--server host:port] [--ca-pin sha256:...] [--token-file path] [--force]
  forgecloud-agent run
  forgecloud-agent uninstall [--remove-workloads [--remove-volumes]]
  forgecloud-agent version
`

// errUsage marks mistakes in the command line.
var errUsage = errors.New("invalid usage")

// app is the process environment, replaced by tests.
type app struct {
	stdout, stderr io.Writer
	// root prefixes every agent file. It is empty outside tests.
	root   string
	getenv func(string) string
	// terminal opens the controlling terminal, to ask for the token.
	terminal func() (*os.File, error)
	// system runs a host command with fixed arguments.
	system  func(ctx context.Context, name string, args ...string) ([]byte, error)
	euid    func() int
	docker  string
	timings connection.Timings
}

func newApp() *app {
	return &app{
		stdout: os.Stdout, stderr: os.Stderr,
		getenv:   os.Getenv,
		terminal: func() (*os.File, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) },
		system: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		},
		euid:   os.Geteuid,
		docker: dockerx.DefaultSocket,
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := newApp().main(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

// main runs one command and returns the exit status.
func (a *app) main(ctx context.Context, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	}
	var err error
	switch command, rest := args[0], args[1:]; command {
	case "enroll":
		err = a.enroll(ctx, rest)
	case "run":
		err = a.serve(ctx, rest)
	case "uninstall":
		err = a.uninstall(ctx, rest)
	case "version", "--version":
		fmt.Fprintln(a.stdout, version.Version)
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, usage)
	default:
		fmt.Fprintf(a.stderr, "forgecloud-agent: unknown command %q\n%s", command, usage)
		return exitUsage
	}
	switch {
	case err == nil || errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintf(a.stderr, "forgecloud-agent: %v\n", err)
		return exitUsage
	case errors.Is(err, connection.ErrEnrolmentRequired):
		return exitEnrolmentRequired
	default:
		fmt.Fprintf(a.stderr, "forgecloud-agent: %v\n", err)
		return exitFailure
	}
}

// parse reads the flags of a command, which takes no other arguments.
func (a *app) parse(flags *flag.FlagSet, args []string) error {
	flags.SetOutput(a.stderr)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		// The flag package has printed the reason.
		return fmt.Errorf("%w of %s", errUsage, flags.Name())
	}
	if flags.NArg() > 0 {
		// Not echoed: it may be a token pasted by mistake.
		return fmt.Errorf("%w: %s takes no arguments", errUsage, flags.Name())
	}
	return nil
}

// path places an agent file below the root.
func (a *app) path(p string) string { return filepath.Join(a.root, p) }
