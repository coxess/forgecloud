package gateway

import (
	"context"
	"errors"
	"sync"

	"github.com/google/uuid"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/servers"
)

// Reasons the gateway itself gives for closing a stream. The servers module
// uses servers.ErrRevoked and servers.ErrSilent.
var (
	errReplaced = errors.New("replaced by a newer stream of the same server")
	errShutdown = errors.New("the control plane is shutting down")
)

// Registry holds the stream of each connected agent. The servers module closes
// streams through it, so it exists before the gateway.
type Registry struct {
	mu       sync.Mutex
	sessions map[uuid.UUID]*session
	closed   bool
}

var _ servers.Connections = (*Registry)(nil)

type session struct {
	serverID uuid.UUID
	// end closes the stream with a reason.
	end context.CancelCauseFunc
	// wake tells the stream to look for work.
	wake chan struct{}
	// cancel holds jobs the agent is to stop.
	cancel chan uuid.UUID
	// out holds other messages for the agent.
	out chan *agentv1.ControlMessage
}

func newSession(serverID uuid.UUID, end context.CancelCauseFunc) *session {
	return &session{serverID: serverID, end: end, wake: make(chan struct{}, 1), cancel: make(chan uuid.UUID, 16), out: make(chan *agentv1.ControlMessage, 64)}
}

// NewRegistry returns an empty Registry.
func NewRegistry() *Registry {
	return &Registry{sessions: map[uuid.UUID]*session{}}
}

// Disconnect closes the stream of a server, if one is open.
func (r *Registry) Disconnect(serverID uuid.UUID, reason error) {
	r.mu.Lock()
	s := r.sessions[serverID]
	delete(r.sessions, serverID)
	r.mu.Unlock()
	if s != nil {
		s.end(reason)
	}
}

// Wake lets the stream of a server look for jobs and route changes. A server
// that is not connected finds them when it connects.
func (r *Registry) Wake(serverID uuid.UUID) {
	if s := r.session(serverID); s != nil {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
}

// Cancel asks a connected agent to stop a job. A lost request is repeated when
// the agent reconnects.
func (r *Registry) Cancel(serverID, jobID uuid.UUID) {
	if s := r.session(serverID); s != nil {
		select {
		case s.cancel <- jobID:
		default:
		}
	}
}

func (r *Registry) session(serverID uuid.UUID) *session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessions[serverID]
}

// Send passes a message to a connected agent, or drops it.
func (r *Registry) Send(serverID uuid.UUID, m *agentv1.ControlMessage) {
	if s := r.session(serverID); s != nil {
		select {
		case s.out <- m:
		default:
		}
	}
}

// Count is the number of connected agents.
func (r *Registry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions)
}

// Connected reports whether a stream of the server is open.
func (r *Registry) Connected(serverID uuid.UUID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.sessions[serverID]
	return ok
}

// add registers a stream and closes an older one of the same server. It returns
// false once the registry is closed.
func (r *Registry) add(s *session) bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return false
	}
	old := r.sessions[s.serverID]
	r.sessions[s.serverID] = s
	r.mu.Unlock()
	if old != nil {
		old.end(errReplaced)
	}
	return true
}

func (r *Registry) remove(s *session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions[s.serverID] == s {
		delete(r.sessions, s.serverID)
	}
}

// close ends every stream for a shutdown and refuses new ones.
func (r *Registry) close() {
	r.mu.Lock()
	sessions := r.sessions
	r.sessions = map[uuid.UUID]*session{}
	r.closed = true
	r.mu.Unlock()
	for _, s := range sessions {
		s.end(errShutdown)
	}
}
