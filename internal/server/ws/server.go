package ws

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/logs"
)

// Limits of docs/04-api/api-overview.md.
const (
	maxSubscriptions = 20
	maxSockets       = 5
	recheckEvery     = 60 * time.Second
	pingEvery        = 30 * time.Second
	// pollEvery finds changes that nothing announced.
	pollEvery = 3 * time.Second
	tailLines = 200
)

// Topics.
const (
	topicDeploymentStatus  = "deployment.status"
	topicDeploymentLogs    = "deployment.logs"
	topicApplicationLogs   = "application.logs"
	topicApplicationStatus = "application.status"
	topicServerStatus      = "server.status"
)

// Source answers subscriptions. Every method authorizes the principal.
type Source interface {
	// Deployment returns the summary and whether the deployment is over.
	Deployment(ctx context.Context, p authz.Principal, id uuid.UUID) (data any, over bool, err error)
	// Logs returns stored lines after a sequence number.
	Logs(ctx context.Context, p authz.Principal, id uuid.UUID, after int64) (lines []LogLine, complete bool, err error)
	// Application returns the status of an application and its server.
	Application(ctx context.Context, p authz.Principal, id uuid.UUID) (data any, serverID uuid.UUID, err error)
	// ApplicationLogs authorizes a live log view and returns its server.
	ApplicationLogs(ctx context.Context, p authz.Principal, id uuid.UUID) (serverID uuid.UUID, err error)
	Server(ctx context.Context, p authz.Principal, id uuid.UUID) (data any, err error)
}

// Agents starts and stops live tails.
type Agents interface {
	Connected(serverID uuid.UUID) bool
	Send(serverID uuid.UUID, m *agentv1.ControlMessage)
}

// LogLine is the data of a log event.
type LogLine struct {
	Seq      int64     `json:"seq"`
	Stream   string    `json:"stream"`
	Phase    string    `json:"phase"`
	LoggedAt time.Time `json:"logged_at"`
	Content  string    `json:"content"`
}

// Line converts a stored line.
func Line(l logs.Line) LogLine {
	return LogLine{Seq: l.Seq, Stream: l.Stream, Phase: l.Phase, LoggedAt: l.LoggedAt.UTC(), Content: l.Content}
}

// Options are the dependencies of a Server.
type Options struct {
	// Authenticate returns the user of a request. It is called again every
	// minute, so that a revoked session closes the socket.
	Authenticate func(*http.Request) (authz.Principal, error)
	// Origin is the only accepted Origin header.
	Origin string
	Source Source
	Agents Agents
	Hub    *logs.Hub
	Log    *slog.Logger
}

// Server serves GET /api/v1/ws.
type Server struct {
	o       Options
	mu      sync.Mutex
	sockets map[uuid.UUID]int
}

// New returns a Server.
func New(o Options) *Server { return &Server{o: o, sockets: map[uuid.UUID]int{}} }

type request struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Topic      string `json:"topic"`
	ResourceID string `json:"resource_id"`
	AfterSeq   int64  `json:"after_seq"`
}

type message struct {
	Type  string `json:"type"`
	ID    string `json:"id,omitempty"`
	Topic string `json:"topic,omitempty"`
	Data  any    `json:"data,omitempty"`
	Code  string `json:"code,omitempty"`
}

type subscription struct {
	cancel context.CancelFunc
}

type socket struct {
	s         *Server
	c         *conn
	principal authz.Principal
	mu        sync.Mutex
	subs      map[string]*subscription
	work      sync.WaitGroup
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != s.o.Origin {
		http.Error(w, "Cross-origin requests are not allowed.", http.StatusForbidden)
		return
	}
	p, err := s.o.Authenticate(r)
	if err != nil {
		http.Error(w, "Sign in first.", http.StatusUnauthorized)
		return
	}
	if !s.enter(p.UserID) {
		http.Error(w, "Too many open sockets.", http.StatusTooManyRequests)
		return
	}
	defer s.leave(p.UserID)
	c, err := upgrade(w, r)
	if err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	sock := &socket{s: s, c: c, principal: p, subs: map[string]*subscription{}}
	defer func() {
		cancel()
		sock.work.Wait()
		c.close(closeNormal)
	}()
	sock.work.Go(func() { sock.keep(ctx, r) })
	for {
		data, err := c.read()
		if errors.Is(err, errProtocol) {
			c.close(closeProtocol)
		}
		if err != nil {
			return
		}
		var req request
		if json.Unmarshal(data, &req) != nil || req.ID == "" || len(req.ID) > 64 {
			c.close(closeProtocol)
			return
		}
		switch req.Type {
		case "subscribe":
			sock.subscribe(ctx, req)
		case "unsubscribe":
			sock.drop(req.ID, nil)
		default:
			sock.fail(req, apperr.MalformedRequest)
		}
	}
}

func (s *Server) enter(user uuid.UUID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sockets[user] >= maxSockets {
		return false
	}
	s.sockets[user]++
	return true
}

func (s *Server) leave(user uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sockets[user]--; s.sockets[user] <= 0 {
		delete(s.sockets, user)
	}
}

// keep pings and closes the socket once the session is gone.
func (k *socket) keep(ctx context.Context, r *http.Request) {
	ping, recheck := time.NewTicker(pingEvery), time.NewTicker(recheckEvery)
	defer ping.Stop()
	defer recheck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if k.c.write(opPing, nil) != nil {
				_ = k.c.nc.Close()
				return
			}
		case <-recheck.C:
			p, err := k.s.o.Authenticate(r.WithContext(ctx))
			// A changed role takes a new socket.
			if err != nil || p != k.principal {
				k.c.close(closePolicy)
				return
			}
		}
	}
}

func (k *socket) send(m message) bool {
	data, err := json.Marshal(m)
	if err != nil {
		k.s.o.Log.Error("encode socket message", slog.Any("error", err))
		return false
	}
	if k.c.write(opText, data) != nil {
		_ = k.c.nc.Close()
		return false
	}
	return true
}

func (k *socket) fail(req request, code apperr.Code) {
	k.send(message{Type: "error", ID: req.ID, Topic: req.Topic, Code: string(code)})
}

// drop removes a subscription. With only set, it removes that one and not a
// newer one of the same ID.
func (k *socket) drop(id string, only *subscription) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if sub := k.subs[id]; sub != nil && (only == nil || sub == only) {
		sub.cancel()
		delete(k.subs, id)
	}
}

func (k *socket) subscribe(ctx context.Context, req request) {
	resource, err := uuid.Parse(req.ResourceID)
	if err != nil {
		k.fail(req, apperr.NotFound)
		return
	}
	k.mu.Lock()
	if k.subs[req.ID] != nil || len(k.subs) >= maxSubscriptions {
		k.mu.Unlock()
		k.fail(req, apperr.RateLimited)
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	sub := &subscription{cancel: cancel}
	k.subs[req.ID] = sub
	k.mu.Unlock()

	k.work.Go(func() {
		defer k.drop(req.ID, sub)
		err := k.run(ctx, req, resource)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			code := apperr.CodeOf(err)
			if code == apperr.Internal {
				k.s.o.Log.Error("subscription failed", slog.String("topic", req.Topic), slog.Any("error", err))
			}
			k.fail(req, code)
		default:
			k.send(message{Type: "end", ID: req.ID, Topic: req.Topic})
		}
	})
}

// run serves one subscription. It returns nil when nothing more will come.
func (k *socket) run(ctx context.Context, req request, id uuid.UUID) error {
	switch req.Topic {
	case topicDeploymentStatus:
		changed, stop := k.s.o.Hub.Watch(id)
		defer stop()
		return k.follow(ctx, req, changed, func() (any, bool, error) {
			return k.s.o.Source.Deployment(ctx, k.principal, id)
		})
	case topicDeploymentLogs:
		return k.deploymentLogs(ctx, req, id)
	case topicApplicationStatus:
		return k.follow(ctx, req, nil, func() (any, bool, error) {
			data, _, err := k.s.o.Source.Application(ctx, k.principal, id)
			return data, false, err
		})
	case topicServerStatus:
		return k.follow(ctx, req, nil, func() (any, bool, error) {
			data, err := k.s.o.Source.Server(ctx, k.principal, id)
			return data, false, err
		})
	case topicApplicationLogs:
		return k.applicationLogs(ctx, req, id)
	default:
		return apperr.New(apperr.ValidationFailed, "Unknown topic.")
	}
}

// follow sends the data of read whenever it differs from what was sent.
func (k *socket) follow(ctx context.Context, req request, changed <-chan struct{}, read func() (any, bool, error)) error {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	var last []byte
	for first := true; ; first = false {
		data, over, err := read()
		if err != nil {
			return err
		}
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if first && !k.send(message{Type: "subscribed", ID: req.ID, Topic: req.Topic}) {
			return nil
		}
		if string(encoded) != string(last) {
			last = encoded
			if !k.send(message{Type: "event", ID: req.ID, Topic: req.Topic, Data: json.RawMessage(encoded)}) {
				return nil
			}
		}
		if over {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		case <-tick.C:
		}
	}
}

// deploymentLogs reads the store from the last line sent, so that there is
// neither a gap nor a duplicate.
func (k *socket) deploymentLogs(ctx context.Context, req request, id uuid.UUID) error {
	changed, stop := k.s.o.Hub.Watch(id)
	defer stop()
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	after := max(req.AfterSeq, 0)
	for first := true; ; first = false {
		lines, complete, err := k.s.o.Source.Logs(ctx, k.principal, id, after)
		if err != nil {
			return err
		}
		if first && !k.send(message{Type: "subscribed", ID: req.ID, Topic: req.Topic}) {
			return nil
		}
		for _, l := range lines {
			if ctx.Err() != nil || !k.send(message{Type: "event", ID: req.ID, Topic: req.Topic, Data: l}) {
				return nil
			}
			after = l.Seq
		}
		if complete {
			return nil
		}
		if len(lines) == logs.MaxPage {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
		case <-tick.C:
		}
	}
}

// applicationLogs asks the agent to stream the output of a container.
func (k *socket) applicationLogs(ctx context.Context, req request, id uuid.UUID) error {
	server, err := k.s.o.Source.ApplicationLogs(ctx, k.principal, id)
	if err != nil {
		return err
	}
	offline := apperr.New("server_offline", "The server is offline.")
	if !k.s.o.Agents.Connected(server) {
		return offline
	}
	tail, lines, closeTail := k.s.o.Hub.OpenTail(server)
	defer closeTail()
	k.s.o.Agents.Send(server, &agentv1.ControlMessage{Body: &agentv1.ControlMessage_StartLogTail{
		StartLogTail: &agentv1.StartLogTail{TailId: tail.String(), ApplicationId: id.String(), TailLines: tailLines},
	}})
	defer k.s.o.Agents.Send(server, &agentv1.ControlMessage{Body: &agentv1.ControlMessage_StopLogTail{
		StopLogTail: &agentv1.StopLogTail{TailId: tail.String()},
	}})
	if !k.send(message{Type: "subscribed", ID: req.ID, Topic: req.Topic}) {
		return nil
	}
	tick := time.NewTicker(recheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case l := <-lines:
			if !k.send(message{Type: "event", ID: req.ID, Topic: req.Topic, Data: Line(l)}) {
				return nil
			}
		case <-tick.C:
			// Permission is checked again, and a lost tail ends.
			if _, err := k.s.o.Source.ApplicationLogs(ctx, k.principal, id); err != nil {
				return err
			}
			if !k.s.o.Agents.Connected(server) {
				return offline
			}
		}
	}
}
