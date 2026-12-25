package router

import (
	"context"
	"errors"
	"strings"
	"testing"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

type memory struct{ s *agentv1.RouteSnapshot }

func (m *memory) Snapshot() (*agentv1.RouteSnapshot, error) { return m.s, nil }
func (m *memory) SaveSnapshot(s *agentv1.RouteSnapshot) error {
	m.s = s
	return nil
}

func snapshot(generation uint64, host string) *agentv1.RouteSnapshot {
	return &agentv1.RouteSnapshot{Generation: generation, Routes: []*agentv1.Route{{Hostname: host, ApplicationId: "app-1"}}}
}

func TestApply(t *testing.T) {
	var loaded string
	var refuse error
	r := &Router{
		Store: &memory{},
		Load: func(_ context.Context, config []byte) error {
			if refuse == nil {
				loaded = string(config)
			}
			return refuse
		},
		Probe: func(_ context.Context, h string) *agentv1.CertificateState {
			return &agentv1.CertificateState{Hostname: h}
		},
	}
	got := r.Apply(t.Context(), snapshot(2, "a.example.com"))
	if got.Error != "" || got.Generation != 2 || len(got.Certificates) != 1 {
		t.Fatal(got)
	}
	for _, want := range []string{`"listen":"unix//run/caddy/admin.sock"`, `{file./etc/caddy/upstreams/app-1}`, `"stream_close_delay":"5m"`, `"status_code":503`} {
		if !strings.Contains(loaded, want) {
			t.Errorf("configuration lacks %s: %s", want, loaded)
		}
	}
	if got := r.Apply(t.Context(), snapshot(1, "old.example.com")); got.Generation != 2 || strings.Contains(loaded, "old.example.com") {
		t.Error("an older generation was applied", got)
	}
	refuse = errors.New("refused")
	if got := r.Apply(t.Context(), snapshot(3, "b.example.com")); got.Error == "" || r.Generation() != 2 {
		t.Error("a refused configuration was persisted", got)
	}
	for _, bad := range []string{"*.example.com", "10.0.0.1", "single", "a.example.com/{env.X}"} {
		if _, err := Render(snapshot(1, bad)); err == nil {
			t.Errorf("accepted hostname %q", bad)
		}
	}
}

// A certificate is issued after the load, and a load before Caddy runs fails.
// Refresh reports the first and retries the second.
func TestRefresh(t *testing.T) {
	var loadErr error = errors.New("caddy is not running")
	valid := false
	r := &Router{
		Store: &memory{},
		Load:  func(context.Context, []byte) error { return loadErr },
		Probe: func(_ context.Context, host string) *agentv1.CertificateState {
			return &agentv1.CertificateState{Hostname: host, Valid: valid}
		},
	}
	if got := r.Refresh(t.Context()); got != nil {
		t.Fatalf("without routes: %v", got)
	}
	r.Apply(t.Context(), &agentv1.RouteSnapshot{Generation: 1, Routes: []*agentv1.Route{{Hostname: "a.example.com", ApplicationId: "app"}}})
	if got := r.Refresh(t.Context()); got.GetError() == "" {
		t.Fatalf("still failing: %v", got)
	}
	loadErr = nil
	if got := r.Refresh(t.Context()); got.GetError() != "" || r.Generation() != 1 || got.GetCertificates()[0].GetValid() {
		t.Fatalf("retry: %v, generation %d", got, r.Generation())
	}
	valid = true
	if got := r.Refresh(t.Context()); !got.GetCertificates()[0].GetValid() || got.GetGeneration() != 1 {
		t.Fatalf("probe again: %v", got)
	}
}
