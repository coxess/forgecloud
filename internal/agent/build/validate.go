package build

import (
	"net/url"
	"path"
	"regexp"
	"strings"

	"github.com/coxess/forgecloud/internal/agent/policy"
)

var (
	// identifier is safe in image names, volume names and paths.
	identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	branchName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/+@-]{0,254}$`)
	// filePath excludes commas and "=", which buildctl options read as
	// separators.
	filePath   = regexp.MustCompile(`^[A-Za-z0-9._ /@+-]{0,255}$`)
	secretName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// source is a request after validation.
type source struct {
	url        *url.URL
	contextDir string // cleaned, "." for the root
	dockerfile string // cleaned, relative to contextDir
}

func invalid(message string) *Error { return &Error{Code: CodeInvalidRequest, Message: message} }

// validate repeats the checks of the API. The agent does not rely on them.
func validate(req Request, p policy.Policy) (source, error) {
	for _, id := range []string{req.JobID, req.DeploymentID, req.ApplicationID} {
		if !identifier.MatchString(id) {
			return source{}, invalid("malformed identifier")
		}
	}
	u, err := url.Parse(req.RepoURL)
	// Port 443 only: the egress rules allow web ports, and only https is used.
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return source{}, invalid("the repository must be an https URL without credentials, query or port")
	}
	if !p.AllowsGitHost(u.Hostname()) {
		return source{}, invalid("the local policy does not allow this Git host")
	}
	b := req.Branch
	if !branchName.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "@{") ||
		strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") {
		return source{}, invalid("malformed branch name")
	}
	contextDir, err := relative(req.ContextDir, ".")
	if err != nil {
		return source{}, err
	}
	dockerfile, err := relative(req.DockerfilePath, "Dockerfile")
	if err != nil {
		return source{}, err
	}
	for name := range req.Secrets {
		if !secretName.MatchString(name) {
			return source{}, invalid("malformed build variable name")
		}
	}
	if c := req.Credential; c != nil && len(c.Password) == 0 {
		return source{}, invalid("empty Git credential")
	}
	return source{url: u, contextDir: contextDir, dockerfile: dockerfile}, nil
}

// relative cleans a path inside the repository. Absolute paths and ".." are
// refused, not resolved.
func relative(p, fallback string) (string, error) {
	if p == "" {
		return fallback, nil
	}
	if !filePath.MatchString(p) || strings.HasPrefix(p, "/") {
		return "", invalid("paths must be relative, without special characters")
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return "", invalid(`paths must not contain ".."`)
		}
	}
	return path.Clean(p), nil
}
