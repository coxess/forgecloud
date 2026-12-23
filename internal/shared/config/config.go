// Package config reads process configuration from environment variables.
// Secrets are read from files named by variables ending in _FILE.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/coxess/forgecloud/internal/shared/secret"
)

// Loader collects values and every problem found, so that a misconfigured
// process reports all of them at once.
type Loader struct {
	getenv func(string) string
	errs   []error
}

// New returns a Loader reading through getenv, usually os.Getenv.
func New(getenv func(string) string) *Loader { return &Loader{getenv: getenv} }

// Err returns all problems found so far, or nil.
func (l *Loader) Err() error { return errors.Join(l.errs...) }

func (l *Loader) fail(name, format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, args...)))
}

// String returns the variable or def when unset.
func (l *Loader) String(name, def string) string {
	if v := l.getenv(name); v != "" {
		return v
	}
	return def
}

// Required returns the variable and records an error when unset.
func (l *Loader) Required(name string) string {
	v := l.getenv(name)
	if v == "" {
		l.fail(name, "is required")
	}
	return v
}

// Bool parses a boolean, returning def when unset.
func (l *Loader) Bool(name string, def bool) bool {
	v := l.getenv(name)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail(name, "must be true or false")
		return def
	}
	return b
}

// Duration parses a positive Go duration, returning def when unset.
func (l *Loader) Duration(name string, def time.Duration) time.Duration {
	v := l.getenv(name)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		l.fail(name, "must be a positive duration such as 30s")
		return def
	}
	return d
}

// SecretFile reads the file named by the variable. The file must not be
// accessible to group or other users. Trailing newlines are removed.
func (l *Loader) SecretFile(name string) secret.String {
	path := l.Required(name)
	if path == "" {
		return secret.String{}
	}
	value, err := ReadSecretFile(path)
	if err != nil {
		l.fail(name, "%v", err)
	}
	return value
}

// ReadSecretFile applies the SecretFile rules to path.
func ReadSecretFile(path string) (secret.String, error) {
	info, err := os.Stat(path)
	if err != nil {
		return secret.String{}, err
	}
	if !info.Mode().IsRegular() {
		return secret.String{}, fmt.Errorf("%s is not a regular file", path)
	}
	if perm := info.Mode().Perm(); perm&fs.FileMode(0o077) != 0 {
		return secret.String{}, fmt.Errorf("%s has mode %#o, expected no access for group or others", path, perm)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return secret.String{}, err
	}
	value := strings.TrimRight(string(data), "\r\n")
	if value == "" {
		return secret.String{}, fmt.Errorf("%s is empty", path)
	}
	return secret.New(value), nil
}
