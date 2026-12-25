//go:build spike

// Spike S-1: does the rootless builder work, and do its limits hold? It runs
// the real engine against the fixtures of this repository, fetched from GitHub,
// and needs root, Docker and iptables.
package s1buildkit

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/build"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/egress"
	"github.com/coxess/forgecloud/internal/agent/policy"
)

const fixtures = "test/spikes/s1buildkit/fixtures"

func env(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set", name)
	}
	return v
}

func engine(t *testing.T, p policy.Policy) *build.Engine {
	t.Helper()
	docker, err := dockerx.New(dockerx.DefaultSocket)
	if err != nil {
		t.Fatal(err)
	}
	secrets, err := os.MkdirTemp("/run", "forgecloud-spike-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(secrets) })
	return build.New(build.Options{
		Docker: docker, Guard: egress.New(docker, nil), Policy: p,
		WorkDir: t.TempDir(), SecretDir: secrets,
	})
}

func request(t *testing.T, fixture string) (build.Request, *bytes.Buffer) {
	log := &bytes.Buffer{}
	id := strings.ToLower(fixture)
	return build.Request{
		JobID: "job-" + id, DeploymentID: "dep-" + id, ApplicationID: "app-" + id,
		RepoURL:    "https://github.com/" + env(t, "SPIKE_REPO"),
		Branch:     env(t, "SPIKE_BRANCH"),
		ContextDir: fixtures + "/" + fixture,
		Log:        log,
	}, log
}

func run(t *testing.T, p policy.Policy, req build.Request, log *bytes.Buffer) (build.Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	e := engine(t, p)
	start := time.Now()
	res, err := e.Build(ctx, req)
	t.Logf("%s: %v, error %v\n%s", req.ContextDir, time.Since(start).Round(time.Second), err, log)
	left := command(t, "docker", "ps", "-aq", "--filter", "label=forgecloud.role=build")
	if left != "" {
		t.Errorf("build containers were left behind: %s", left)
	}
	return res, err
}

func command(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func succeed(t *testing.T, fixture string, change func(*build.Request)) (build.Result, string) {
	t.Helper()
	req, log := request(t, fixture)
	if change != nil {
		change(&req)
	}
	res, err := run(t, policy.Default(), req, log)
	if err != nil {
		t.Fatal(err)
	}
	return res, log.String()
}

func TestSampleBuild(t *testing.T) {
	res, _ := succeed(t, "basic", nil)
	// SHA-1 or, as in this repository, SHA-256.
	if (len(res.CommitSHA) != 40 && len(res.CommitSHA) != 64) || !strings.HasPrefix(res.ImageID, "sha256:") {
		t.Fatalf("result = %+v", res)
	}
	if out := command(t, "docker", "run", "--rm", res.ImageID); out != "hello" {
		t.Errorf("the image printed %q", out)
	}
	// The second build finds the cache volume of the application.
	_, log := succeed(t, "basic", nil)
	if !strings.Contains(log, "CACHED") {
		t.Error("the second build used no cache")
	}
}

func TestBuildSecret(t *testing.T) {
	const canary = "spike-canary-value"
	res, log := succeed(t, "secret", func(r *build.Request) {
		r.Secrets = map[string][]byte{"CANARY": []byte(canary)}
	})
	for what, text := range map[string]string{
		"log":     log,
		"inspect": command(t, "docker", "image", "inspect", res.ImageID),
		"history": command(t, "docker", "history", "--no-trunc", res.ImageID),
	} {
		if strings.Contains(text, canary) {
			t.Errorf("the build secret is in the %s", what)
		}
	}
}

func TestLimitsAndFailures(t *testing.T) {
	small := policy.Default()
	small.MaxMemoryMB = 256
	short := policy.Default()
	short.MaxBuildSeconds = 45
	tests := []struct {
		name, fixture, want string
		policy              policy.Policy
		change              func(*build.Request)
	}{
		{"failing step", "fail", build.CodeBuildFailed, policy.Default(), nil},
		{"out of memory", "oom", build.CodeBuildOutOfMemory, small, nil},
		{"time limit", "slow", build.CodeBuildTimeout, short, nil},
		{"missing branch", "basic", build.CodeGitRefNotFound, policy.Default(), func(r *build.Request) { r.Branch = "no-such-branch" }},
		{"missing repository", "basic", build.CodeGitAuthFailed, policy.Default(), func(r *build.Request) { r.RepoURL += "-no-such" }},
		{"refused credential", "basic", build.CodeGitAuthFailed, policy.Default(), func(r *build.Request) {
			r.RepoURL += "-no-such"
			r.Credential = &build.Credential{Password: []byte("wrong-token")}
		}},
		{"Dockerfile links out", "escape", build.CodeDockerfileNotFound, policy.Default(), nil},
		{"context links out", "escape/context-link/root", build.CodeDockerfileNotFound, policy.Default(), nil},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, log := request(t, test.fixture)
			req.JobID, req.DeploymentID, req.ApplicationID = "job-limit", "dep-limit", "app-limit"
			if test.change != nil {
				test.change(&req)
			}
			_, err := run(t, test.policy, req, log)
			var failure *build.Error
			if !errors.As(err, &failure) || failure.Code != test.want {
				t.Errorf("error = %v, want %s", err, test.want)
			}
		})
	}
}

// The process limit must contain a fork bomb. The host has to stay usable,
// whatever code the build ends with.
func TestForkBomb(t *testing.T) {
	short := policy.Default()
	short.MaxBuildSeconds = 120
	req, log := request(t, "forkbomb")
	if _, err := run(t, short, req, log); err == nil {
		t.Error("4000 processes ran under a limit of 1024")
	}
	command(t, "true")
}
