// Command forgecloud-server is the Control Plane: the HTTP API, the agent
// gateway and the background loops in one process. See
// docs/02-architecture/control-plane.md.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/coxess/forgecloud/internal/shared/version"
)

const (
	exitFailure = 1
	exitUsage   = 2
)

const usage = `Usage:
  forgecloud-server serve
  forgecloud-server migrate
  forgecloud-server admin create-ca
  forgecloud-server admin create-bootstrap-token
  forgecloud-server version

Configuration comes from FORGECLOUD_ environment variables, listed in
docs/06-development/development-environment.md.
`

// errUsage marks mistakes in the command line.
var errUsage = errors.New("invalid usage")

// app is the process environment, replaced by tests.
type app struct {
	stdout, stderr io.Writer
	getenv         func(string) string
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process without waiting for requests.
	context.AfterFunc(ctx, stop)
	a := &app{stdout: os.Stdout, stderr: os.Stderr, getenv: os.Getenv}
	os.Exit(a.run(ctx, os.Args[1:]))
}

func (a *app) run(ctx context.Context, args []string) int {
	err := a.command(ctx, args)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprint(a.stderr, usage)
		return exitUsage
	default:
		fmt.Fprintf(a.stderr, "forgecloud-server: %v\n", err)
		return exitFailure
	}
}

func (a *app) command(ctx context.Context, args []string) error {
	var name string
	switch {
	case len(args) == 1:
		name = args[0]
	case len(args) == 2 && args[0] == "admin":
		name = args[0] + " " + args[1]
	}
	switch name {
	case "serve":
		return a.serve(ctx)
	case "migrate":
		return a.migrate(ctx)
	case "admin create-ca":
		return a.createCA()
	case "admin create-bootstrap-token":
		return a.createBootstrapToken(ctx)
	case "version":
		fmt.Fprintln(a.stdout, version.Version)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, usage)
		return nil
	default:
		return errUsage
	}
}
