package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoaderReportsAllProblems(t *testing.T) {
	env := map[string]string{"B": "maybe", "D": "-1s"}
	l := New(func(k string) string { return env[k] })
	l.Required("R")
	l.Bool("B", false)
	l.Duration("D", time.Second)

	err := l.Err()
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, name := range []string{"R:", "B:", "D:"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("missing %s in %q", name, err)
		}
	}
}

func TestReadSecretFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(path, []byte("value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadSecretFile(path)
	if err != nil || got.Expose() != "value" {
		t.Fatalf("got %q, %v", got.Expose(), err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadSecretFile(path); err == nil {
		t.Fatal("world-readable file was accepted")
	}
}
