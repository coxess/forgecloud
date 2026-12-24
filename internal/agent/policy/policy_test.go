package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// installed is the file the installer writes.
const installed = `{
  "max_memory_mb": 0,
  "max_cpu_millis": 0,
  "max_build_seconds": 1200,
  "allowed_git_hosts": [],
  "application_dns": ["1.1.1.1", "9.9.9.9"]
}
`

func loadContent(t *testing.T, content string) (Policy, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

func TestLoadDefaults(t *testing.T) {
	for name, content := range map[string]string{"installed": installed, "empty object": "{}\n"} {
		p, err := loadContent(t, content)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(p, Default()) {
			t.Errorf("%s: %+v", name, p)
		}
	}
	p, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil || !reflect.DeepEqual(p, Default()) {
		t.Errorf("missing file: %+v, %v", p, err)
	}
}

func TestLoad(t *testing.T) {
	p, err := loadContent(t, `{"max_memory_mb": 1024, "max_cpu_millis": 1500, "max_build_seconds": 600,
		"allowed_git_hosts": ["GitHub.com.", "git.internal", "10.0.0.5"], "application_dns": ["10.0.0.2"]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := Policy{
		MaxMemoryMB: 1024, MaxCPUMillis: 1500, MaxBuildSeconds: 600,
		AllowedGitHosts: []string{"github.com", "git.internal", "10.0.0.5"},
		ApplicationDNS:  []string{"10.0.0.2"},
	}
	if !reflect.DeepEqual(p, want) {
		t.Errorf("%+v", p)
	}
}

func TestLoadRefusesDoubtfulFiles(t *testing.T) {
	tests := map[string]struct{ content, want string }{
		"not JSON":           {"max_memory_mb: 1", "invalid character"},
		"unknown field":      {`{"max_memroy_mb": 1}`, "unknown field"},
		"trailing data":      {`{} {}`, "after the policy"},
		"negative":           {`{"max_memory_mb": -1}`, "cannot unmarshal"},
		"no build time":      {`{"max_build_seconds": 0}`, "max_build_seconds"},
		"longer builds":      {`{"max_build_seconds": 1201}`, "max_build_seconds"},
		"host with scheme":   {`{"allowed_git_hosts": ["https://github.com"]}`, "allowed_git_hosts"},
		"host with port":     {`{"allowed_git_hosts": ["github.com:443"]}`, "allowed_git_hosts"},
		"empty host":         {`{"allowed_git_hosts": [""]}`, "allowed_git_hosts"},
		"long host":          {`{"allowed_git_hosts": ["` + strings.Repeat("a.", 127) + `a"]}`, "allowed_git_hosts"},
		"no resolver":        {`{"application_dns": []}`, "application_dns"},
		"null resolver":      {`{"application_dns": null}`, "application_dns"},
		"resolver name":      {`{"application_dns": ["dns.google"]}`, "application_dns"},
		"IPv6 resolver":      {`{"application_dns": ["2606:4700:4700::1111"]}`, "application_dns"},
		"loopback resolver":  {`{"application_dns": ["127.0.0.53"]}`, "application_dns"},
		"metadata resolver":  {`{"application_dns": ["169.254.169.254"]}`, "application_dns"},
		"multicast resolver": {`{"application_dns": ["224.0.0.251"]}`, "application_dns"},
		"zero resolver":      {`{"application_dns": ["0.0.0.0"]}`, "application_dns"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := loadContent(t, tt.content)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestLoadChecksTheFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("directory: %v", err)
	}
	path := filepath.Join(dir, "policy.json")
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for mode, ok := range map[os.FileMode]bool{0o600: true, 0o644: true, 0o620: false, 0o602: false} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); (err == nil) != ok {
			t.Errorf("mode %#o: %v", mode, err)
		}
	}
	// A path below a file cannot be opened, which is not the same as missing.
	if _, err := Load(filepath.Join(path, "policy.json")); err == nil {
		t.Error("unreadable path accepted")
	}
}

func TestAllowsGitHost(t *testing.T) {
	if !Default().AllowsGitHost("anything.example") {
		t.Error("an empty list allows any host")
	}
	p := Policy{AllowedGitHosts: []string{"github.com"}}
	for host, want := range map[string]bool{
		"github.com": true, "GITHUB.com.": true, "api.github.com": false, "github.com.evil.example": false, "": false,
	} {
		if got := p.AllowsGitHost(host); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
}

func TestCheckResources(t *testing.T) {
	if err := Default().CheckResources(1<<20, 64000); err != nil {
		t.Errorf("no ceilings: %v", err)
	}
	p := Policy{MaxMemoryMB: 512, MaxCPUMillis: 1000}
	tests := []struct {
		memory, cpu uint32
		ok          bool
	}{
		{512, 1000, true},
		{513, 1000, false},
		{512, 1001, false},
		{0, 0, true},
	}
	for _, tt := range tests {
		if err := p.CheckResources(tt.memory, tt.cpu); (err == nil) != tt.ok {
			t.Errorf("%d MB, %d millicores: %v", tt.memory, tt.cpu, err)
		}
	}
}
