package logs

import (
	"sync"

	"github.com/google/uuid"
)

// tailBuffer is how many lines a slow reader of a live tail may lag behind
// before lines are dropped for it.
const tailBuffer = 512

// Hub wakes watchers of deployments and carries live tails. It lives in memory,
// which is enough for a single Control Plane process.
type Hub struct {
	mu       sync.Mutex
	watchers map[uuid.UUID]map[chan struct{}]bool
	tails    map[uuid.UUID]tail
}

type tail struct {
	serverID uuid.UUID
	lines    chan Line
}

// NewHub returns an empty Hub.
func NewHub() *Hub {
	return &Hub{watchers: map[uuid.UUID]map[chan struct{}]bool{}, tails: map[uuid.UUID]tail{}}
}

// Watch returns a channel that receives after the deployment or its log
// changed. Notices are merged while the receiver is busy.
func (h *Hub) Watch(deploymentID uuid.UUID) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.watchers[deploymentID] == nil {
		h.watchers[deploymentID] = map[chan struct{}]bool{}
	}
	h.watchers[deploymentID][ch] = true
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.watchers[deploymentID], ch)
		if len(h.watchers[deploymentID]) == 0 {
			delete(h.watchers, deploymentID)
		}
	}
}

// Changed wakes the watchers of a deployment.
func (h *Hub) Changed(deploymentID uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.watchers[deploymentID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// OpenTail registers a live tail that only the agent of serverID may feed.
func (h *Hub) OpenTail(serverID uuid.UUID) (uuid.UUID, <-chan Line, func()) {
	id := uuid.New()
	t := tail{serverID: serverID, lines: make(chan Line, tailBuffer)}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tails[id] = t
	return id, t.lines, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.tails, id)
	}
}

// Feed passes lines to a tail. It returns false when the tail is gone.
func (h *Hub) Feed(serverID, tailID uuid.UUID, lines []Line) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	t, ok := h.tails[tailID]
	if !ok || t.serverID != serverID {
		return false
	}
	for _, l := range lines {
		select {
		case t.lines <- l:
		default:
		}
	}
	return true
}
