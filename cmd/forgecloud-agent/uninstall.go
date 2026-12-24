package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
)

// uninstall stops the service and removes the binary and the identity. The
// policy stays, being root's own configuration. This version creates no
// containers, volumes or firewall rules, so there are none to remove.
func (a *app) uninstall(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	workloads := flags.Bool("remove-workloads", false, "also remove the containers ForgeCloud created")
	volumes := flags.Bool("remove-volumes", false, "with --remove-workloads, also delete their volumes and data")
	if err := a.parse(flags, args); err != nil {
		return err
	}
	if *volumes && !*workloads {
		return fmt.Errorf("%w: --remove-volumes needs --remove-workloads", errUsage)
	}
	if a.euid() != 0 {
		return errors.New("uninstall needs root")
	}

	switch _, err := os.Stat(a.path(unitPath)); {
	case err == nil:
		if err := a.systemctl(ctx, "disable", "--now", unitName); err != nil {
			return fmt.Errorf("stop the service, nothing was removed: %w", err)
		}
		if err := atomicfile.Remove(a.path(unitPath)); err != nil {
			return err
		}
		if err := a.systemctl(ctx, "daemon-reload"); err != nil {
			return err
		}
		fmt.Fprintln(a.stdout, "Stopped and removed the service.")
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}

	var errs []error
	for _, path := range []string{identityDir, jobsDir, stateDir + "/work"} {
		errs = append(errs, os.RemoveAll(a.path(path)))
	}
	for _, path := range []string{statusPath, stateDir + "/state.json", envPath} {
		errs = append(errs, atomicfile.Remove(a.path(path)))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	// Removed only if empty.
	_ = os.Remove(a.path(stateDir))
	_ = os.Remove(a.path(configDir))
	fmt.Fprintln(a.stdout, "Removed the identity and local state.")

	// The binary goes last, so that a failed uninstall can be run again.
	for _, path := range []string{binaryPath + ".previous", binaryPath} {
		if err := atomicfile.Remove(a.path(path)); err != nil {
			return err
		}
	}
	fmt.Fprintln(a.stdout, "Removed the agent.")
	if _, err := os.Stat(a.path(policyPath)); err == nil {
		fmt.Fprintf(a.stdout, "Kept %s.\n", policyPath)
	}
	if *workloads {
		fmt.Fprintln(a.stdout, "This agent version creates no containers or volumes, so none were removed.")
	}
	fmt.Fprintln(a.stdout, "Now delete or revoke the server in the dashboard.")
	return nil
}

func (a *app) systemctl(ctx context.Context, args ...string) error {
	out, err := a.system(ctx, "systemctl", args...)
	if err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
