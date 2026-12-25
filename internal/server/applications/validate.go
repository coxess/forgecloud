package applications

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/projects"
)

const (
	maxPath = 1024
	// The database columns are 32 bit. The server's policy sets real ceilings.
	maxMemoryMB  = 1 << 22
	maxCPUMillis = 1 << 22
)

// validate checks and normalises the settings and returns the repository host.
func validate(a *Application) (string, error) {
	var fields []apperr.FieldError
	bad := func(field, code, message string) {
		fields = append(fields, apperr.FieldError{Field: field, Code: code, Message: message})
	}
	name, ok := projects.CheckName(a.Name, 100)
	if a.Name = name; !ok {
		fields = append(fields, projects.BadName)
	}
	if !projects.CheckSlug(a.Slug) {
		fields = append(fields, projects.BadSlug)
	}
	host, code, message := parseGitURL(a.GitURL)
	if code != "" {
		bad("git_url", code, message)
	}
	if !validBranch(a.GitBranch) {
		bad("git_branch", "invalid_branch", "Enter a valid Git branch name.")
	}
	if !validPath(a.ContextDir) {
		bad("context_dir", "invalid_path", "Use a relative path without \"..\".")
	}
	if !validPath(a.DockerfilePath) {
		bad("dockerfile_path", "invalid_path", "Use a relative path without \"..\".")
	}
	if a.ContainerPort < 1 || a.ContainerPort > 65535 {
		bad("container_port", "out_of_range", "Use a port from 1 to 65535.")
	}
	if p := a.HealthPath; p != nil && (len(*p) > maxPath || !strings.HasPrefix(*p, "/") || hasSpaceOrControl(*p)) {
		bad("health_path", "invalid_path", "Start with \"/\" and use no spaces.")
	}
	if a.HealthTimeoutSeconds < 5 || a.HealthTimeoutSeconds > 600 {
		bad("health_timeout_seconds", "out_of_range", "Use 5 to 600 seconds.")
	}
	if a.MemoryMB < 32 || a.MemoryMB > maxMemoryMB {
		bad("memory_mb", "out_of_range", "Use at least 32 MB.")
	}
	if a.CPUMillis < 50 || a.CPUMillis > maxCPUMillis {
		bad("cpu_millis", "out_of_range", "Use at least 50 millicores.")
	}
	if len(fields) > 0 {
		return "", apperr.Invalid(fields...)
	}
	return host, nil
}

func hasSpaceOrControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0
}

// parseGitURL returns the lower-case host of a repository URL, or why the URL
// is refused.
func parseGitURL(raw string) (host, code, message string) {
	if len(raw) > 2048 || hasSpaceOrControl(raw) || strings.Contains(raw, "\\") {
		return "", "invalid_url", "Enter a repository URL without spaces."
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "invalid_url", "Enter a repository URL."
	}
	if u.Scheme != "https" {
		return "", "invalid_scheme", "Use an https:// URL."
	}
	host = strings.ToLower(u.Hostname())
	switch {
	case u.User != nil:
		return "", "credentials_in_url", "Remove the user name and use a Git credential."
	case u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#"):
		return "", "invalid_url", "Remove the query and fragment."
	case !projects.IsDNSName(host):
		return "", "invalid_host", "Use a DNS host name."
	case u.Port() != "" && u.Port() != "443", strings.HasSuffix(u.Host, ":"):
		return "", "invalid_port", "Only port 443 is allowed."
	case strings.Trim(u.Path, "/") == "":
		return "", "invalid_url", "The URL has no repository path."
	}
	return host, "", ""
}

// validBranch follows git check-ref-format for refs/heads/<name>.
func validBranch(name string) bool {
	if name == "" || len(name) > 255 || name == "@" || strings.HasPrefix(name, "-") || strings.HasSuffix(name, ".") ||
		strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.ContainsAny(name, " ~^:?*[\\") ||
		strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// validPath accepts a relative path that cannot leave the repository.
func validPath(p string) bool {
	if p == "" || len(p) > maxPath || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") ||
		strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}
