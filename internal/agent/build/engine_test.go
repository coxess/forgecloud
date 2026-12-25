package build

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/policy"
)

const sha = "0123456789012345678901234567890123456789"

// fakeDocker plays the fetch and the build on the host paths of the mounts.
type fakeDocker struct {
	files    map[string]string // the repository
	links    map[string]string
	specs    []dockerx.BuildContainer
	gitExit  int
	gitSays  string
	build    dockerx.BuildExit
	hang     bool
	labels   map[string]string
	onBuild  func(dockerx.BuildContainer)
	gitCreds string
}

func mounted(spec dockerx.BuildContainer, target string) string {
	for _, m := range spec.Mounts {
		if m.Target == target {
			return m.Source
		}
	}
	return ""
}

func (f *fakeDocker) BuildRun(ctx context.Context, spec dockerx.BuildContainer, out io.Writer) (dockerx.BuildExit, error) {
	f.specs = append(f.specs, spec)
	if spec.Entrypoint[0] == "git" {
		if dir := mounted(spec, "/run/forgecloud-git"); dir != "" {
			data, err := os.ReadFile(filepath.Join(dir, "credentials"))
			if err != nil {
				return dockerx.BuildExit{}, err
			}
			f.gitCreds = string(data)
		}
		if f.gitExit != 0 {
			_, _ = io.WriteString(out, f.gitSays)
			return dockerx.BuildExit{Code: f.gitExit}, nil
		}
		dir := mounted(spec, "/workspace/source")
		files := map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/refs/heads/main": sha + "\n"}
		for _, set := range []map[string]string{files, f.files} {
			for name, content := range set {
				p := filepath.Join(dir, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, []byte(content), 0o600)); err != nil {
					return dockerx.BuildExit{}, err
				}
			}
		}
		for name, target := range f.links {
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				return dockerx.BuildExit{}, err
			}
		}
		return dockerx.BuildExit{}, nil
	}
	if f.onBuild != nil {
		f.onBuild(spec)
	}
	if f.hang {
		<-ctx.Done()
		return dockerx.BuildExit{}, ctx.Err()
	}
	if f.build.Code == 0 {
		if err := os.WriteFile(filepath.Join(mounted(spec, "/output"), "image.tar"), []byte("tar"), 0o600); err != nil {
			return dockerx.BuildExit{}, err
		}
	}
	return f.build, nil
}

func (f *fakeDocker) BuildRemoveContainers(context.Context) error    { return nil }
func (f *fakeDocker) BuildEnsureImage(context.Context, string) error { return nil }
func (f *fakeDocker) BuildEnsureVolume(context.Context, string, map[string]string) error {
	return nil
}

func (f *fakeDocker) BuildLoadImage(context.Context, io.Reader, string) (dockerx.BuildImage, error) {
	labels := f.labels
	if labels == nil {
		labels = map[string]string{"forgecloud.deployment_id": "dep1"}
	}
	return dockerx.BuildImage{ID: "sha256:abc", Labels: labels}, nil
}

type guard struct{ err error }

func (g guard) Ensure(context.Context) error { return g.err }

func newEngine(t *testing.T, docker *fakeDocker) *Engine {
	t.Helper()
	dir := t.TempDir()
	e := New(Options{
		Docker: docker, Guard: guard{}, Policy: policy.Default(),
		WorkDir: filepath.Join(dir, "work"), SecretDir: filepath.Join(dir, "secret"),
	})
	e.chown = func(string, int, int) error { return nil }
	e.diskFree = func(string) (uint64, uint64, error) { return 50 << 30, 100 << 30, nil }
	e.apparmor = filepath.Join(dir, "profiles")
	return e
}

func request() Request {
	return Request{
		JobID: "job1", DeploymentID: "dep1", ApplicationID: "app1",
		RepoURL: "https://example.com/a/b.git", Branch: "main",
	}
}

func code(err error) string {
	var failure *Error
	if errors.As(err, &failure) {
		return failure.Code
	}
	return ""
}

func assertEmpty(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s still has %d entries", dir, len(entries))
		}
	}
}

func TestBuild(t *testing.T) {
	docker := &fakeDocker{files: map[string]string{"Dockerfile": "FROM scratch\n"}}
	e := newEngine(t, docker)
	req := request()
	req.Credential = &Credential{Password: []byte("t0k:en/@ x")}
	req.Secrets = map[string][]byte{"NPM_TOKEN": []byte("hunter2")}
	var phases []Phase
	var commit string
	req.OnPhase = func(p Phase) { phases = append(phases, p) }
	req.OnCommit = func(s string) { commit = s }
	docker.onBuild = func(spec dockerx.BuildContainer) {
		if _, err := os.Stat(filepath.Join(e.SecretDir, "job1", "git")); !errors.Is(err, os.ErrNotExist) {
			t.Error("the Git credential still exists during the build")
		}
		data, err := os.ReadFile(filepath.Join(mounted(spec, "/run/forgecloud-secrets"), "NPM_TOKEN"))
		if err != nil || string(data) != "hunter2" {
			t.Errorf("build secret = %q, %v", data, err)
		}
	}

	res, err := e.Build(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res != (Result{ImageID: "sha256:abc", CommitSHA: sha}) || commit != sha {
		t.Errorf("result = %+v, commit %q", res, commit)
	}
	if !slices.Equal(phases, []Phase{PhaseFetch, PhaseBuild, PhaseLoad}) {
		t.Errorf("phases = %v", phases)
	}
	if want := "https://git:t0k%3Aen%2F%40%20x@example.com\n"; docker.gitCreds != want {
		t.Errorf("credential line = %q", docker.gitCreds)
	}
	for _, spec := range docker.specs {
		all := strings.Join(slices.Concat(spec.Cmd, spec.Env), " ")
		for _, secret := range []string{"t0k", "hunter2"} {
			if strings.Contains(all, secret) {
				t.Errorf("%s: a secret is in the arguments or environment", spec.Name)
			}
		}
		for _, m := range spec.Mounts {
			if strings.Contains(m.Source, "docker.sock") {
				t.Errorf("%s mounts the Docker socket", spec.Name)
			}
		}
	}
	fetch, builder := docker.specs[0], docker.specs[1]
	if !fetch.Confined || fetch.Rootless || mounted(builder, "/run/forgecloud-git") != "" {
		t.Error("fetch or builder specification is wrong")
	}
	if builder.MemoryBytes != 2<<30 || builder.NanoCPUs != 2e9 || builder.PidsLimit != 1024 || builder.AppArmorProfile != "" {
		t.Errorf("builder limits = %+v", builder)
	}
	assertEmpty(t, e.WorkDir, e.SecretDir)
}

func TestPolicyLowersLimitsAndProfileIsUsedWhenLoaded(t *testing.T) {
	docker := &fakeDocker{files: map[string]string{"Dockerfile": "FROM scratch\n"}}
	e := newEngine(t, docker)
	e.Policy.MaxMemoryMB, e.Policy.MaxCPUMillis = 512, 500
	if err := os.WriteFile(e.apparmor, []byte("docker-default (enforce)\nforgecloud-buildkit (unconfined)\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Build(t.Context(), request()); err != nil {
		t.Fatal(err)
	}
	b := docker.specs[1]
	if b.MemoryBytes != 512<<20 || b.NanoCPUs != 5e8 || b.AppArmorProfile != AppArmorProfile {
		t.Errorf("builder = %+v", b)
	}
}

func TestRefusedRequests(t *testing.T) {
	tests := map[string]func(*Request){
		"http":               func(r *Request) { r.RepoURL = "http://example.com/a" },
		"ssh":                func(r *Request) { r.RepoURL = "ssh://git@example.com/a" },
		"file":               func(r *Request) { r.RepoURL = "file:///etc" },
		"ext helper":         func(r *Request) { r.RepoURL = "ext::sh -c id" },
		"option as url":      func(r *Request) { r.RepoURL = "--upload-pack=id" },
		"credentials in url": func(r *Request) { r.RepoURL = "https://u:p@example.com/a" },
		"other port":         func(r *Request) { r.RepoURL = "https://example.com:8443/a" },
		"option as branch":   func(r *Request) { r.Branch = "--upload-pack=id" },
		"branch traversal":   func(r *Request) { r.Branch = "a/../b" },
		"context traversal":  func(r *Request) { r.ContextDir = "a/../../etc" },
		"absolute context":   func(r *Request) { r.ContextDir = "/etc" },
		"absolute file":      func(r *Request) { r.DockerfilePath = "/etc/passwd" },
		"option separator":   func(r *Request) { r.ContextDir = "a,src=/etc" },
		"secret name":        func(r *Request) { r.Secrets = map[string][]byte{"../x": nil} },
		"identifier":         func(r *Request) { r.ApplicationID = "../app" },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			docker := &fakeDocker{}
			req := request()
			change(&req)
			_, err := newEngine(t, docker).Build(t.Context(), req)
			if code(err) != CodeInvalidRequest || len(docker.specs) != 0 {
				t.Errorf("error = %v, %d containers", err, len(docker.specs))
			}
		})
	}
}

func TestPolicyGitHosts(t *testing.T) {
	e := newEngine(t, &fakeDocker{})
	e.Policy.AllowedGitHosts = []string{"github.com"}
	if _, err := e.Build(t.Context(), request()); code(err) != CodeInvalidRequest {
		t.Errorf("error = %v", err)
	}
}

// A repository must not make the agent read, or the builder send, files from
// outside itself.
func TestMaliciousRepository(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		links               map[string]string
		context, dockerfile string
	}{
		"Dockerfile links out":          {links: map[string]string{"Dockerfile": filepath.Join(outside, "Dockerfile")}},
		"Dockerfile links up":           {links: map[string]string{"Dockerfile": "../../../etc/passwd"}},
		"context links out":             {links: map[string]string{"app": outside}, context: "app"},
		"context links to the root":     {links: map[string]string{"app": "/"}, context: "app", dockerfile: "etc/passwd"},
		"directory in the path escapes": {links: map[string]string{"d": outside}, dockerfile: "d/Dockerfile"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			docker := &fakeDocker{links: test.links}
			e := newEngine(t, docker)
			req := request()
			req.ContextDir, req.DockerfilePath = test.context, test.dockerfile
			_, err := e.Build(t.Context(), req)
			if code(err) != CodeDockerfileNotFound || len(docker.specs) != 1 {
				t.Errorf("error = %v, %d containers", err, len(docker.specs))
			}
			assertEmpty(t, e.WorkDir, e.SecretDir)
		})
	}
}

func TestMaliciousHead(t *testing.T) {
	docker := &fakeDocker{files: map[string]string{".git/HEAD": "ref: ../../../../etc/hostname\n"}}
	if _, err := newEngine(t, docker).Build(t.Context(), request()); err == nil || len(docker.specs) != 1 {
		t.Errorf("error = %v", err)
	}
}

func TestMissingDockerfileListsProjectFiles(t *testing.T) {
	docker := &fakeDocker{files: map[string]string{"web/package.json": "{}"}}
	req := request()
	req.ContextDir = "web"
	_, err := newEngine(t, docker).Build(t.Context(), req)
	if code(err) != CodeDockerfileNotFound || !strings.Contains(err.Error(), "found: package.json") {
		t.Errorf("error = %v", err)
	}
}

func TestFailureCodes(t *testing.T) {
	ok := map[string]string{"Dockerfile": "FROM scratch\n"}
	tests := map[string]struct {
		docker *fakeDocker
		want   string
	}{
		"auth":          {&fakeDocker{gitExit: 128, gitSays: "fatal: Authentication failed for 'x'"}, CodeGitAuthFailed},
		"branch":        {&fakeDocker{gitExit: 128, gitSays: "fatal: Remote branch x not found in upstream origin"}, CodeGitRefNotFound},
		"network":       {&fakeDocker{gitExit: 128, gitSays: "fatal: unable to access: Could not resolve host"}, CodeGitUnreachable},
		"build":         {&fakeDocker{files: ok, build: dockerx.BuildExit{Code: 1}}, CodeBuildFailed},
		"memory":        {&fakeDocker{files: ok, build: dockerx.BuildExit{Code: 1, OOMKilled: true}}, CodeBuildOutOfMemory},
		"swapped image": {&fakeDocker{files: ok, labels: map[string]string{}}, CodeBuildFailed},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			e := newEngine(t, test.docker)
			if _, err := e.Build(t.Context(), request()); code(err) != test.want {
				t.Errorf("error = %v, want %s", err, test.want)
			}
			assertEmpty(t, e.WorkDir, e.SecretDir)
		})
	}
}

func TestTimeoutAndCancel(t *testing.T) {
	files := map[string]string{"Dockerfile": "FROM scratch\n"}
	e := newEngine(t, &fakeDocker{files: files, hang: true})
	e.Policy.MaxBuildSeconds = 1
	if _, err := e.Build(t.Context(), request()); code(err) != CodeBuildTimeout {
		t.Errorf("error = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	e.Policy.MaxBuildSeconds = 60
	if _, err := e.Build(ctx, request()); !errors.Is(err, context.DeadlineExceeded) || code(err) != "" {
		t.Errorf("error = %v", err)
	}
	assertEmpty(t, e.WorkDir, e.SecretDir)
}

func TestPreflightRefuses(t *testing.T) {
	docker := &fakeDocker{}
	e := newEngine(t, docker)
	e.diskFree = func(string) (uint64, uint64, error) { return 6 << 30, 100 << 30, nil }
	if _, err := e.Build(t.Context(), request()); code(err) != CodeInsufficientDisk {
		t.Errorf("error = %v", err)
	}
	e = newEngine(t, docker)
	e.Guard = guard{errors.New("no iptables")}
	if _, err := e.Build(t.Context(), request()); err == nil {
		t.Error("built without network rules")
	}
	if len(docker.specs) != 0 {
		t.Errorf("%d containers ran", len(docker.specs))
	}
}
