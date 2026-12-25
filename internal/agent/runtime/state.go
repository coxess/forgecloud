package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"sync"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Release is what is needed to run and probe one deployment's container. It
// holds no environment values.
type Release struct {
	DeploymentID string `json:"deployment_id"`
	ProjectID    string `json:"project_id"`
	Port         uint32 `json:"port"`
	HealthPath   string `json:"health_path,omitempty"`
	ImageID      string `json:"image_id"`
	HasVolumes   bool   `json:"has_volumes,omitempty"`
}

// App is the state of one application on this server.
type App struct {
	// Active is nil when the application has no container.
	Active *Release `json:"active,omitempty"`
	// Pending is the release being switched to. After a restart the upstream
	// file says whether the switch happened.
	Pending *Release `json:"pending,omitempty"`
	// Stopped is set while a user has the application stopped.
	Stopped bool `json:"stopped,omitempty"`
	// Images are those of successful deployments, newest first.
	Images []string `json:"images,omitempty"`
}

type stateFile struct {
	Apps   map[string]App  `json:"apps"`
	Routes json.RawMessage `json:"routes,omitempty"`
}

// State is state.json.
type State struct {
	path string
	mu   sync.Mutex
	data stateFile
}

// OpenState reads state.json. A missing file is an empty state.
func OpenState(path string) (*State, error) {
	s := &State{path: path}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read state: %w", err)
	default:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, fmt.Errorf("read state %s: %w", path, err)
		}
	}
	if s.data.Apps == nil {
		s.data.Apps = map[string]App{}
	}
	return s, nil
}

func (s *State) save() error {
	raw, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	return atomicfile.Write(s.path, raw, 0o600)
}

// App returns a copy of an application's state.
func (s *State) App(id string) (App, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.data.Apps[id]
	return a, ok
}

// Apps returns a copy of all applications.
func (s *State) Apps() map[string]App {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.data.Apps)
}

// Update changes one application and persists it.
func (s *State) Update(id string, change func(*App)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.data.Apps[id]
	change(&a)
	s.data.Apps[id] = a
	return s.save()
}

// Delete forgets an application.
func (s *State) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data.Apps, id)
	return s.save()
}

// Snapshot returns the last applied routes, empty if none.
func (s *State) Snapshot() (*agentv1.RouteSnapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &agentv1.RouteSnapshot{}
	if s.data.Routes == nil {
		return out, nil
	}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(s.data.Routes, out); err != nil {
		return nil, fmt.Errorf("read stored routes: %w", err)
	}
	return out, nil
}

// SaveSnapshot persists the applied routes.
func (s *State) SaveSnapshot(r *agentv1.RouteSnapshot) error {
	raw, err := protojson.Marshal(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.Routes = raw
	return s.save()
}
