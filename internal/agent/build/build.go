// Package build turns a Git repository into an image on this server. See
// docs/02-architecture/build-engine.md.
package build

import (
	"context"
	"io"
)

// Phase is a step of a build, reported through Request.OnPhase.
type Phase string

// The phases in the order they happen.
const (
	PhaseFetch Phase = "fetch"
	PhaseBuild Phase = "build"
	PhaseLoad  Phase = "load"
)

// Log receives raw build output. A write may block, which slows the build.
// The receiver splits, scrubs and ships it.
type Log = io.Writer

// Credential authenticates the fetch. It never reaches the build.
type Credential struct {
	Username string
	Password []byte
}

// Request describes one build.
type Request struct {
	JobID         string
	DeploymentID  string
	ApplicationID string

	RepoURL        string
	Branch         string
	Credential     *Credential // nil for a public repository
	ContextDir     string      // relative to the repository root, empty for the root
	DockerfilePath string      // relative to the context directory, "Dockerfile" by default

	// Secrets are the variables available at build, exposed as BuildKit secrets.
	Secrets map[string][]byte

	Log      Log              // may be nil
	OnPhase  func(Phase)      // may be nil
	OnCommit func(sha string) // may be nil
}

// Result is a successful build.
type Result struct {
	ImageID   string
	CommitSHA string
}

// Builder turns a repository into an image ID. Buildpacks would be a second
// implementation.
type Builder interface {
	// Build returns an *Error for a failed build and ctx.Err() when cancelled.
	Build(ctx context.Context, req Request) (Result, error)
	// Cleanup removes containers and workspaces left by earlier runs. It must
	// not run while a build does.
	Cleanup(ctx context.Context) error
}

// The failure codes of the build engine.
const (
	CodeInvalidRequest     = "invalid_request"
	CodeInsufficientDisk   = "insufficient_disk"
	CodeGitAuthFailed      = "git_auth_failed"
	CodeGitRefNotFound     = "git_ref_not_found"
	CodeGitUnreachable     = "git_unreachable"
	CodeSourceTooLarge     = "source_too_large"
	CodeDockerfileNotFound = "dockerfile_not_found"
	CodeBuildFailed        = "build_failed"
	CodeBuildTimeout       = "build_timeout"
	CodeBuildOutOfMemory   = "build_out_of_memory"
)

// Error is a build failure with a code the Control Plane understands. Message
// carries no secret.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }
