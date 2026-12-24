package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	"github.com/coxess/forgecloud/internal/agent/connection"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/metrics"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/config"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// enroll exchanges a single-use token for this server's identity. The token is
// read from a file or typed, never passed as an argument.
func (a *app) enroll(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("enroll", flag.ContinueOnError)
	server := flags.String("server", "", "Control Plane gateway as host:port")
	caPin := flags.String("ca-pin", "", "SHA-256 pin of the Control Plane CA")
	tokenFile := flags.String("token-file", "", "file holding the enrolment token, mode 0600")
	force := flags.Bool("force", false, "replace an existing identity")
	if err := a.parse(flags, args); err != nil {
		return err
	}
	if strings.HasPrefix(*tokenFile, "fce_") {
		return fmt.Errorf("%w: --token-file takes the path of a file holding the token, never the token", errUsage)
	}
	s, err := a.settings()
	if err != nil {
		return err
	}
	if *server != "" {
		s.server = *server
	}
	if *caPin != "" {
		s.caPin = *caPin
	}
	if s.server == "" || s.caPin == "" {
		return fmt.Errorf("%w: --server and --ca-pin are required", errUsage)
	}
	if _, err := connection.ServerHost(s.server); err != nil {
		return err
	}
	if err := pki.ValidatePin(s.caPin); err != nil {
		return err
	}
	store := connection.NewStore(a.path(identityDir))
	if !*force {
		id, err := store.Load()
		if err == nil {
			return fmt.Errorf("already enrolled as server %s, use --force to replace the identity", id.ServerID)
		}
		if !errors.Is(err, connection.ErrNotEnrolled) {
			return fmt.Errorf("%w (use --force to replace it)", err)
		}
	}
	// Fail before the token is used up if the identity cannot be saved.
	if err := atomicfile.MkdirAll(a.path(identityDir), 0o700); err != nil {
		return fmt.Errorf("create the identity directory, this needs root: %w", err)
	}
	token, err := a.token(ctx, *tokenFile)
	if err != nil {
		return err
	}
	id, err := connection.Enroll(ctx, connection.EnrollOptions{
		Server: s.server,
		CAPin:  s.caPin,
		Token:  token,
		Info:   a.hostInfo(ctx),
	})
	if errors.Is(err, connection.ErrTokenRefused) {
		return fmt.Errorf("%w: create a new one in the dashboard", err)
	}
	if err != nil {
		return err
	}
	if err := store.Save(id); err != nil {
		return fmt.Errorf("the token is used up, create a new one after fixing this: %w", err)
	}
	if *tokenFile != "" {
		if err := os.Remove(*tokenFile); err != nil {
			fmt.Fprintf(a.stderr, "forgecloud-agent: the used token file is still there: %v\n", err)
		}
	}
	if err := a.saveSettings(s.server, s.caPin); err != nil {
		return fmt.Errorf("enrolled, but %s could not be written: %w", envPath, err)
	}
	fmt.Fprintf(a.stdout, "Enrolled as server %s. The certificate is valid until %s.\n",
		id.ServerID, id.Certificate.NotAfter.UTC().Format(time.RFC3339))
	return nil
}

// token reads the enrolment token from file, or asks for it on the terminal.
func (a *app) token(ctx context.Context, file string) (secret.String, error) {
	if file != "" {
		content, err := config.ReadSecretFile(file)
		if err != nil {
			return secret.String{}, fmt.Errorf("read the token file: %w", err)
		}
		token := secret.New(strings.TrimSpace(content.Expose()))
		if !connection.ValidToken(token) {
			return secret.String{}, fmt.Errorf("%s does not hold an enrolment token", file)
		}
		return token, nil
	}
	tty, err := a.terminal()
	if err != nil {
		return secret.String{}, fmt.Errorf("no terminal to ask for the token, use --token-file: %w", err)
	}
	defer tty.Close()
	for range 3 {
		line, err := readHidden(ctx, tty, "Enrolment token: ")
		if err != nil {
			return secret.String{}, fmt.Errorf("read the token: %w", err)
		}
		if token := secret.New(strings.TrimSpace(line)); connection.ValidToken(token) {
			return token, nil
		}
		fmt.Fprintln(tty, "That is not an enrolment token. It is fce_ followed by 43 characters.")
	}
	return secret.String{}, errors.New("no enrolment token given")
}

// hostInfo describes this server, with the Docker version if Docker answers.
func (a *app) hostInfo(ctx context.Context) *agentv1.AgentInfo {
	info := metrics.HostInfo("/proc", "/etc/os-release")
	docker, err := dockerx.New(a.docker)
	if err != nil {
		return info
	}
	defer docker.Close()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if v, err := docker.ServerVersion(ctx); err == nil {
		info.DockerVersion = v
	}
	return info
}
