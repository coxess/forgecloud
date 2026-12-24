package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
)

// The keys of agent.env. The process environment overrides the file.
const (
	envServer   = "FORGECLOUD_SERVER"
	envCAPin    = "FORGECLOUD_CA_PIN"
	envLogLevel = "FORGECLOUD_LOG_LEVEL"
)

type settings struct{ server, caPin, logLevel string }

// settings reads agent.env, which need not exist.
func (a *app) settings() (settings, error) {
	lines, err := a.envLines()
	if err != nil {
		return settings{}, err
	}
	file := map[string]string{}
	for _, line := range lines {
		if key, value, ok := assignment(line); ok {
			file[key] = value
		}
	}
	get := func(key string) string {
		if v := a.getenv(key); v != "" {
			return v
		}
		return file[key]
	}
	s := settings{server: get(envServer), caPin: get(envCAPin), logLevel: get(envLogLevel)}
	if s.logLevel == "" {
		s.logLevel = "info"
	}
	return s, nil
}

// saveSettings records the Control Plane in agent.env, keeping other lines.
func (a *app) saveSettings(server, caPin string) error {
	lines, err := a.envLines()
	if err != nil {
		return err
	}
	for _, set := range []struct{ key, value string }{{envServer, server}, {envCAPin, caPin}} {
		line := set.key + "=" + set.value
		same := func(l string) bool { k, _, ok := assignment(l); return ok && k == set.key }
		if i := slices.IndexFunc(lines, same); i >= 0 {
			lines[i] = line
			lines = append(lines[:i+1], slices.DeleteFunc(lines[i+1:], same)...)
		} else {
			lines = append(lines, line)
		}
	}
	if err := atomicfile.MkdirAll(a.path(configDir), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", configDir, err)
	}
	return atomicfile.Write(a.path(envPath), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func (a *app) envLines() ([]string, error) {
	data, err := os.ReadFile(a.path(envPath))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	content := strings.TrimRight(string(data), "\n")
	if content == "" {
		return nil, nil
	}
	return strings.Split(content, "\n"), nil
}

// assignment reads KEY=value, with optional quotes, as systemd would.
func assignment(line string) (key, value string, ok bool) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}
	key, value, ok = strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}
	value = strings.TrimSpace(value)
	if n := len(value); n >= 2 && value[0] == value[n-1] && (value[0] == '"' || value[0] == '\'') {
		value = value[1 : n-1]
	}
	return strings.TrimSpace(key), value, true
}
