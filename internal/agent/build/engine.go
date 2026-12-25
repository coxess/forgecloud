package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/egress"
	"github.com/coxess/forgecloud/internal/agent/policy"
)

// BuildKitImage runs both the fetch and the build: it carries git, buildctl and
// rootless buildkitd. deploy/images/README.md says how to update it.
const BuildKitImage = "moby/buildkit:v0.35.2-rootless@sha256:0d706fe3ed5604c894881c3c2b15a15f786f90520c3e40d3954b93c03db52585"

// AppArmorProfile is used for builds when it is loaded, see
// deploy/images/apparmor.
const AppArmorProfile = "forgecloud-buildkit"

const (
	builderUser  = 1000 // the user of the rootless image
	fetchTimeout = 5 * time.Minute
	maxWorkspace = 1 << 30
	cacheLimitMB = 5 * 1024
	minFreeDisk  = 5 << 30
)

// Docker is what the engine needs from dockerx.
type Docker interface {
	BuildRun(ctx context.Context, spec dockerx.BuildContainer, out io.Writer) (dockerx.BuildExit, error)
	BuildRemoveContainers(ctx context.Context) error
	BuildEnsureImage(ctx context.Context, ref string) error
	BuildEnsureVolume(ctx context.Context, name string, labels map[string]string) error
	BuildLoadImage(ctx context.Context, archive io.Reader, tag string) (dockerx.BuildImage, error)
}

// Guard installs the egress rules.
type Guard interface {
	Ensure(ctx context.Context) error
}

// Options configure an Engine.
type Options struct {
	Docker Docker
	Guard  Guard
	Policy policy.Policy
	// WorkDir holds the workspaces, /var/lib/forgecloud-agent/work.
	WorkDir string
	// SecretDir must be on a tmpfs, /run/forgecloud-agent/build.
	SecretDir string
}

// Engine builds with rootless BuildKit in disposable containers.
type Engine struct {
	Options
	// Replaced by tests that do not run as root or have a small disk.
	chown    func(path string, uid, gid int) error
	diskFree func(path string) (free, total uint64, err error)
	apparmor string // the file listing the loaded profiles
}

var _ Builder = (*Engine)(nil)

// New returns an engine.
func New(o Options) *Engine {
	return &Engine{Options: o, chown: os.Chown, diskFree: diskFree, apparmor: "/sys/kernel/security/apparmor/profiles"}
}

// Cleanup removes containers and workspaces left by earlier runs.
func (e *Engine) Cleanup(ctx context.Context) error {
	failed := []error{e.Docker.BuildRemoveContainers(ctx)}
	for _, dir := range []string{e.WorkDir, e.SecretDir} {
		entries, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
		}
		for _, entry := range entries {
			failed = append(failed, os.RemoveAll(filepath.Join(dir, entry.Name())))
		}
	}
	return errors.Join(failed...)
}

// workspace is the directory tree of one build.
type workspace struct {
	source, output, resolv string
	secrets, credential    string // on tmpfs
}

func (e *Engine) prepare(job string) (workspace, error) {
	w := workspace{
		source:     filepath.Join(e.WorkDir, job, "source"),
		output:     filepath.Join(e.WorkDir, job, "output"),
		resolv:     filepath.Join(e.WorkDir, job, "resolv.conf"),
		secrets:    filepath.Join(e.SecretDir, job, "secrets"),
		credential: filepath.Join(e.SecretDir, job, "git"),
	}
	// A repeated job starts from nothing.
	if err := e.remove(job); err != nil {
		return w, err
	}
	// The parents stay closed to other users. Docker, as root, mounts the
	// children, which belong to the container user.
	for _, dir := range []string{w.source, w.output, w.secrets, w.credential} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return w, err
		}
		if err := e.chown(dir, builderUser, builderUser); err != nil {
			return w, err
		}
	}
	var resolv strings.Builder
	for _, r := range egress.Resolvers {
		resolv.WriteString("nameserver " + r.String() + "\n")
	}
	// Mounted over /etc/resolv.conf, so that Docker's resolver on the loopback
	// address is not used and DNS follows the egress rules.
	if err := os.WriteFile(w.resolv, []byte(resolv.String()), 0o644); err != nil {
		return w, err
	}
	// The mode must not depend on the umask.
	return w, os.Chmod(w.resolv, 0o644)
}

func (e *Engine) remove(job string) error {
	return errors.Join(os.RemoveAll(filepath.Join(e.WorkDir, job)), os.RemoveAll(filepath.Join(e.SecretDir, job)))
}

func (e *Engine) secretFile(name string, data []byte) error {
	if err := os.WriteFile(name, data, 0o400); err != nil {
		return err
	}
	return e.chown(name, builderUser, builderUser)
}

// Build fetches, builds and loads one image.
func (e *Engine) Build(ctx context.Context, req Request) (Result, error) {
	res, err := e.build(ctx, req)
	if err != nil && ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	return res, err
}

func (e *Engine) build(ctx context.Context, req Request) (Result, error) {
	src, err := validate(req, e.Policy)
	if err != nil {
		return Result{}, err
	}
	if req.Log == nil {
		req.Log = io.Discard
	}
	if req.OnPhase == nil {
		req.OnPhase = func(Phase) {}
	}
	if err := e.preflight(ctx); err != nil {
		return Result{}, err
	}
	defer func() {
		if err := e.remove(req.JobID); err != nil {
			fmt.Fprintf(req.Log, "warning: workspace not removed: %v\n", err)
		}
	}()
	w, err := e.prepare(req.JobID)
	if err != nil {
		return Result{}, fmt.Errorf("prepare workspace: %w", err)
	}

	req.OnPhase(PhaseFetch)
	sha, err := e.fetch(ctx, req, src, w)
	if err != nil {
		return Result{}, err
	}
	if req.OnCommit != nil {
		req.OnCommit(sha)
	}
	id, err := e.image(ctx, req, src, w)
	if err != nil {
		return Result{}, err
	}
	return Result{ImageID: id, CommitSHA: sha}, nil
}

// image turns the fetched source into an image.
func (e *Engine) image(ctx context.Context, req Request, src source, w workspace) (string, error) {
	if err := checkDockerfile(w.source, src); err != nil {
		return "", err
	}
	req.OnPhase(PhaseBuild)
	if err := e.solve(ctx, req, src, w); err != nil {
		return "", err
	}
	req.OnPhase(PhaseLoad)
	return e.load(ctx, req, w)
}

func (e *Engine) preflight(ctx context.Context) error {
	if err := os.MkdirAll(e.WorkDir, 0o700); err != nil {
		return err
	}
	free, total, err := e.diskFree(e.WorkDir)
	if err != nil {
		return err
	}
	if need := max(uint64(minFreeDisk), total/10); free < need {
		return &Error{Code: CodeInsufficientDisk, Message: fmt.Sprintf("%d MB free, a build needs %d MB", free>>20, need>>20)}
	}
	if err := e.Guard.Ensure(ctx); err != nil {
		return fmt.Errorf("build refused, the network rules are not in place: %w", err)
	}
	return e.Docker.BuildEnsureImage(ctx, BuildKitImage)
}

func diskFree(dir string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	unit := uint64(st.Frsize)
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	return st.Bavail * unit, st.Blocks * unit, nil
}

// gitArgs is the fetch command. Every value from the request follows an option
// that takes it, or "--", so none can be read as an option.
func gitArgs(req Request, u *url.URL) []string {
	args := []string{
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "http.followRedirects=false",
		"-c", "core.hooksPath=/dev/null",
	}
	if req.Credential != nil {
		args = append(args, "-c", "credential.helper=store --file=/run/forgecloud-git/credentials")
	}
	return append(args, "clone", "--depth=1", "--single-branch", "--no-tags",
		"--branch", req.Branch, "--", u.String(), "/workspace/source")
}

// credentialLine is the format of git credential-store. It binds the secret to
// one host.
func credentialLine(c *Credential, u *url.URL) []byte {
	user := c.Username
	if user == "" {
		user = "git"
	}
	line := url.URL{Scheme: "https", Host: u.Host, User: url.UserPassword(user, string(c.Password))}
	return []byte(line.String() + "\n")
}

func (e *Engine) fetcher(req Request, src source, w workspace) dockerx.BuildContainer {
	spec := dockerx.BuildContainer{
		Name:       "forgecloud-fetch-" + req.JobID,
		Image:      BuildKitImage,
		User:       strconv.Itoa(builderUser) + ":" + strconv.Itoa(builderUser),
		Network:    egress.Network,
		Entrypoint: []string{"git"},
		Cmd:        gitArgs(req, src.url),
		Env: []string{
			"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME=/tmp",
		},
		Mounts: []dockerx.BuildMount{
			{Source: w.source, Target: "/workspace/source"},
			{Source: w.resolv, Target: "/etc/resolv.conf", ReadOnly: true},
		},
		MemoryBytes: 512 << 20,
		NanoCPUs:    1e9,
		PidsLimit:   256,
		Confined:    true,
	}
	if req.Credential != nil {
		spec.Mounts = append(spec.Mounts, dockerx.BuildMount{Source: w.credential, Target: "/run/forgecloud-git", ReadOnly: true})
	}
	return spec
}

func (e *Engine) fetch(ctx context.Context, req Request, src source, w workspace) (string, error) {
	if req.Credential != nil {
		if err := e.secretFile(filepath.Join(w.credential, "credentials"), credentialLine(req.Credential, src.url)); err != nil {
			return "", fmt.Errorf("write git credential: %w", err)
		}
	}
	ctx, cancelTimeout := context.WithTimeout(ctx, fetchTimeout)
	defer cancelTimeout()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	tooLarge := errors.New("too large")
	done := make(chan struct{})
	defer close(done)
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if treeSize(w.source) > maxWorkspace {
					cancel(tooLarge)
					return
				}
			}
		}
	}()

	tail := &tailBuffer{}
	exit, err := e.Docker.BuildRun(ctx, e.fetcher(req, src, w), io.MultiWriter(req.Log, tail))
	// The credential is not needed any longer, and must not exist during the
	// build.
	if rmErr := os.RemoveAll(w.credential); rmErr != nil {
		return "", fmt.Errorf("remove git credential: %w", rmErr)
	}
	switch {
	case errors.Is(context.Cause(ctx), tooLarge) || treeSize(w.source) > maxWorkspace:
		return "", &Error{Code: CodeSourceTooLarge, Message: "the source exceeds 1 GiB"}
	case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
		return "", &Error{Code: CodeGitUnreachable, Message: "the fetch did not finish within 5 minutes"}
	case err != nil:
		return "", err
	case exit.Code != 0:
		return "", gitError(tail.String())
	}
	sha, err := headCommit(w.source)
	if err != nil {
		return "", fmt.Errorf("resolve commit: %w", err)
	}
	return sha, nil
}

// gitError maps the messages of git to a failure code.
func gitError(output string) *Error {
	contains := func(needles ...string) bool {
		return slices.ContainsFunc(needles, func(n string) bool { return strings.Contains(output, n) })
	}
	switch {
	case contains("Authentication failed", "could not read Username", "could not read Password",
		"terminal prompts disabled", "error: 401", "error: 403", "Repository not found"):
		return &Error{Code: CodeGitAuthFailed, Message: "the repository refused access, or does not exist"}
	case contains("Remote branch", "couldn't find remote ref"):
		return &Error{Code: CodeGitRefNotFound, Message: "the branch does not exist"}
	}
	return &Error{Code: CodeGitUnreachable, Message: "git could not fetch the repository, see the log"}
}

func isCommitID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

// headCommit reads the commit of a fresh clone. The files come from git, but
// are still opened without leaving the directory.
func headCommit(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	read := func(name string) (string, error) {
		data, err := root.ReadFile(name)
		return strings.TrimSpace(string(data)), err
	}
	head, err := read(".git/HEAD")
	if err != nil {
		return "", err
	}
	if ref, ok := strings.CutPrefix(head, "ref: "); ok {
		head, err = read(path.Join(".git", ref))
		if errors.Is(err, fs.ErrNotExist) {
			packed, packedErr := read(".git/packed-refs")
			if packedErr != nil {
				return "", packedErr
			}
			for line := range strings.Lines(packed) {
				if sha, name, _ := strings.Cut(strings.TrimSpace(line), " "); name == ref {
					head, err = sha, nil
				}
			}
		}
		if err != nil {
			return "", err
		}
	}
	if !isCommitID(head) {
		return "", errors.New("HEAD is not a commit")
	}
	return head, nil
}

// projectFiles are named in the message when the Dockerfile is missing.
var projectFiles = []string{"package.json", "go.mod", "requirements.txt", "pyproject.toml", "Gemfile", "pom.xml",
	"build.gradle", "Cargo.toml", "composer.json", "index.html", "compose.yaml", "docker-compose.yml"}

// checkDockerfile looks for the Dockerfile without following a link out of the
// repository.
func checkDockerfile(dir string, src source) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := root.Stat(src.contextDir)
	if err != nil || !info.IsDir() {
		return &Error{Code: CodeDockerfileNotFound, Message: "the context directory does not exist in the repository"}
	}
	name := path.Join(src.contextDir, src.dockerfile)
	if info, err := root.Stat(name); err == nil && info.Mode().IsRegular() {
		return nil
	}
	var found []string
	for _, candidate := range projectFiles {
		if _, err := root.Stat(path.Join(src.contextDir, candidate)); err == nil {
			found = append(found, candidate)
		}
	}
	message := name + " is not a file in the repository"
	if len(found) > 0 {
		message += ", found: " + strings.Join(found, ", ")
	}
	return &Error{Code: CodeDockerfileNotFound, Message: message}
}

// solveArgs are the buildctl arguments.
func solveArgs(req Request, src source) []string {
	contextDir := path.Join("/workspace/source", src.contextDir)
	args := []string{
		"build",
		"--frontend", "dockerfile.v0",
		"--local", "context=" + contextDir,
		"--local", "dockerfile=" + path.Join(contextDir, path.Dir(src.dockerfile)),
		"--opt", "filename=" + path.Base(src.dockerfile),
		"--opt", "label:forgecloud.managed=true",
		"--opt", "label:forgecloud.deployment_id=" + req.DeploymentID,
	}
	for _, name := range slices.Sorted(maps.Keys(req.Secrets)) {
		args = append(args, "--secret", "id="+name+",src=/run/forgecloud-secrets/"+name)
	}
	return append(args,
		"--output", "type=docker,name="+imageTag(req)+",dest=/output/image.tar",
		"--progress", "plain")
}

func imageTag(req Request) string {
	return "forgecloud/" + req.ApplicationID + ":" + req.DeploymentID
}

// CacheVolume is the name of an application's build cache.
func CacheVolume(app string) string { return "forgecloud-cache-" + app }

// builder is the specification of the builder container.
func (e *Engine) builder(req Request, src source, w workspace) dockerx.BuildContainer {
	memory, millis := uint32(2048), uint32(2000)
	if limit := e.Policy.MaxMemoryMB; limit > 0 {
		memory = min(memory, limit)
	}
	if limit := e.Policy.MaxCPUMillis; limit > 0 {
		millis = min(millis, limit)
	}
	spec := dockerx.BuildContainer{
		Name:       "forgecloud-build-" + req.JobID,
		Image:      BuildKitImage,
		Network:    egress.Network,
		Entrypoint: []string{"buildctl-daemonless.sh"},
		Cmd:        solveArgs(req, src),
		Env:        []string{"BUILDKITD_FLAGS=--oci-worker-gc --oci-worker-gc-keepstorage=" + strconv.Itoa(cacheLimitMB)},
		Mounts: []dockerx.BuildMount{
			{Source: w.source, Target: "/workspace/source", ReadOnly: true},
			{Source: w.output, Target: "/output"},
			{Source: w.resolv, Target: "/etc/resolv.conf", ReadOnly: true},
			// One cache per application, so that one build cannot poison
			// another through a named cache mount.
			{Source: CacheVolume(req.ApplicationID), Target: "/home/user/.local/share/buildkit", Volume: true},
		},
		MemoryBytes: int64(memory) << 20,
		NanoCPUs:    int64(millis) * 1e6,
		PidsLimit:   1024,
		Rootless:    true,
	}
	if len(req.Secrets) > 0 {
		spec.Mounts = append(spec.Mounts, dockerx.BuildMount{Source: w.secrets, Target: "/run/forgecloud-secrets", ReadOnly: true})
	}
	if loaded, err := os.ReadFile(e.apparmor); err == nil {
		for line := range strings.Lines(string(loaded)) {
			if name, _, _ := strings.Cut(line, " "); name == AppArmorProfile {
				spec.AppArmorProfile = AppArmorProfile
			}
		}
	}
	return spec
}

func (e *Engine) solve(ctx context.Context, req Request, src source, w workspace) error {
	for name, value := range req.Secrets {
		if err := e.secretFile(filepath.Join(w.secrets, name), value); err != nil {
			return fmt.Errorf("write build secret: %w", err)
		}
	}
	labels := map[string]string{"forgecloud.managed": "true", "forgecloud.application_id": req.ApplicationID}
	if err := e.Docker.BuildEnsureVolume(ctx, CacheVolume(req.ApplicationID), labels); err != nil {
		return err
	}
	limit := time.Duration(min(e.Policy.MaxBuildSeconds, policy.MaxBuildSeconds)) * time.Second
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	exit, err := e.Docker.BuildRun(ctx, e.builder(req, src, w), req.Log)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &Error{Code: CodeBuildTimeout, Message: fmt.Sprintf("the build did not finish within %s", limit)}
	case err != nil:
		return err
	case exit.OOMKilled && exit.Code != 0:
		return &Error{Code: CodeBuildOutOfMemory, Message: "the build ran out of memory"}
	case exit.Code != 0:
		return &Error{Code: CodeBuildFailed, Message: "the build failed, see the log"}
	}
	return nil
}

// load gives the archive to Docker. The builder wrote the output directory, so
// it is opened without following links out of it.
func (e *Engine) load(ctx context.Context, req Request, w workspace) (string, error) {
	root, err := os.OpenRoot(w.output)
	if err != nil {
		return "", err
	}
	defer root.Close()
	info, err := root.Lstat("image.tar")
	if err != nil || !info.Mode().IsRegular() {
		return "", &Error{Code: CodeBuildFailed, Message: "the build produced no image"}
	}
	archive, err := root.Open("image.tar")
	if err != nil {
		return "", err
	}
	defer archive.Close()
	image, err := e.Docker.BuildLoadImage(ctx, archive, imageTag(req))
	if err != nil {
		return "", err
	}
	if image.ID == "" || image.Labels["forgecloud.deployment_id"] != req.DeploymentID {
		return "", &Error{Code: CodeBuildFailed, Message: "the loaded image is not the one that was built"}
	}
	return image.ID, nil
}

// treeSize adds up the files under dir. Files that vanish are not counted.
func treeSize(dir string) int64 {
	var size int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	return size
}

// tailBuffer keeps the end of the output, to classify a failure.
type tailBuffer struct{ data []byte }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.data = append(t.data, p...)
	if len(t.data) > 8<<10 {
		t.data = t.data[len(t.data)-8<<10:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.data) }
