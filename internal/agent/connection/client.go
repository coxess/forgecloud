package connection

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// State is what the agent is doing about its connection.
type State string

// The connection states.
const (
	StateConnecting        State = "connecting"
	StateConnected         State = "connected"
	StateEnrolmentRequired State = "enrolment_required"
	StateStopped           State = "stopped"
)

// ErrEnrolmentRequired means the Control Plane will not accept this identity, so
// retrying cannot help. The server must be enrolled again with a new token.
var ErrEnrolmentRequired = errors.New("this server must be enrolled again with a new token")

var (
	errHandshakeTimeout = errors.New("no Welcome from the control plane in time")
	errPlannedReconnect = errors.New("the control plane announced a restart")
	errStreamClosed     = errors.New("the control plane closed the stream")
)

// Journal is the part of the job journal the connection needs.
type Journal interface {
	// Inventory lists unfinished jobs and finished ones not yet acknowledged.
	Inventory() ([]*agentv1.JobState, error)
	// UnackedResults lists the results to send again after connecting.
	UnackedResults() ([]*agentv1.JobResult, error)
	Ack(jobID string) error
}

// Sampler reads the host metrics of a heartbeat.
type Sampler interface {
	Sample() (*agentv1.HostMetrics, error)
}

// Docker reports on the local Docker Engine.
type Docker interface {
	Ping(ctx context.Context) error
	ServerVersion(ctx context.Context) (string, error)
}

// Handler executes what the Control Plane asks for. Offer, Cancel, Routes,
// StartTail and StopTail must not wait for the work they start.
type Handler interface {
	Offer(offer *agentv1.JobOffer, serverID string)
	Cancel(jobID string)
	Routes(snapshot *agentv1.RouteSnapshot)
	StartTail(msg *agentv1.StartLogTail)
	StopTail(tailID string)
	// Outbox carries messages to send.
	Outbox() <-chan *agentv1.AgentMessage
	Containers(ctx context.Context) []*agentv1.ContainerState
	AppliedGeneration() uint64
	// Session runs beside one stream, for uploads, until ctx ends.
	Session(ctx context.Context, client agentv1.AgentServiceClient)
}

// Timings are the protocol's intervals. A zero field takes its default.
type Timings struct {
	Heartbeat        time.Duration // 15 s
	KeepaliveTime    time.Duration // 30 s
	KeepaliveTimeout time.Duration // 10 s
	BackoffMin       time.Duration // 1 s
	BackoffMax       time.Duration // 15 s
	StableAfter      time.Duration // 2 min, after which backoff starts again
	Handshake        time.Duration // 20 s, from dialling to Welcome
	RenewCheck       time.Duration // 1 h
	Call             time.Duration // 30 s, for unary calls
}

// DefaultTimings returns the production intervals.
func DefaultTimings() Timings {
	return Timings{
		Heartbeat:        15 * time.Second,
		KeepaliveTime:    30 * time.Second,
		KeepaliveTimeout: 10 * time.Second,
		BackoffMin:       time.Second,
		BackoffMax:       15 * time.Second,
		StableAfter:      2 * time.Minute,
		Handshake:        20 * time.Second,
		RenewCheck:       time.Hour,
		Call:             30 * time.Second,
	}
}

func (t Timings) withDefaults() Timings {
	d := DefaultTimings()
	or := func(v, def time.Duration) time.Duration {
		if v > 0 {
			return v
		}
		return def
	}
	return Timings{
		Heartbeat:        or(t.Heartbeat, d.Heartbeat),
		KeepaliveTime:    or(t.KeepaliveTime, d.KeepaliveTime),
		KeepaliveTimeout: or(t.KeepaliveTimeout, d.KeepaliveTimeout),
		BackoffMin:       or(t.BackoffMin, d.BackoffMin),
		BackoffMax:       or(t.BackoffMax, d.BackoffMax),
		StableAfter:      or(t.StableAfter, d.StableAfter),
		Handshake:        or(t.Handshake, d.Handshake),
		RenewCheck:       or(t.RenewCheck, d.RenewCheck),
		Call:             or(t.Call, d.Call),
	}
}

// Options configure a Client.
type Options struct {
	// Server is the gateway address as host:port.
	Server  string
	Store   Store
	Journal Journal
	Sampler Sampler
	// Docker is optional. Without it Docker is reported as unavailable.
	Docker Docker
	// Handler is optional. Without it every job is rejected.
	Handler Handler
	// Info describes this host in Hello. DockerVersion is filled in here, and
	// the protocol version too.
	Info    *agentv1.AgentInfo
	Logger  *slog.Logger
	Timings Timings
	// OnState is called on every state change, from the goroutine running Run.
	OnState func(state State, serverID string)
	// Now is the clock for certificates and stable connections.
	Now func() time.Time
	// Rand returns a uniform value in [0, n), for backoff jitter.
	Rand func(n int64) int64
}

// Client keeps the agent connected to the Control Plane.
type Client struct {
	o        Options
	host     string
	identity atomic.Pointer[Identity]
	state    State
}

// New validates the options.
func New(o Options) (*Client, error) {
	host, err := ServerHost(o.Server)
	if err != nil {
		return nil, err
	}
	if o.Journal == nil || o.Sampler == nil || o.Store == (Store{}) {
		return nil, errors.New("connection: a store, a journal and a sampler are required")
	}
	o.Timings = o.Timings.withDefaults()
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Rand == nil {
		o.Rand = rand.Int64N
	}
	return &Client{o: o, host: host}, nil
}

// Run connects and reconnects until ctx ends, which returns nil. It returns
// ErrEnrolmentRequired when the identity is missing, revoked or expired.
func (c *Client) Run(ctx context.Context) error {
	id, err := c.o.Store.Load()
	if errors.Is(err, ErrNotEnrolled) {
		c.setState(StateEnrolmentRequired)
		return fmt.Errorf("%w: %w", ErrEnrolmentRequired, err)
	}
	if err != nil {
		return err
	}
	c.identity.Store(id)
	return c.reconnect(ctx, c.session)
}

// reconnect runs one session after another. A session reports how long its
// stream was established, or zero if it never was.
func (c *Client) reconnect(ctx context.Context, session func(context.Context) (time.Duration, error)) error {
	retry := backoff{base: c.o.Timings.BackoffMin, max: c.o.Timings.BackoffMax, random: c.o.Rand}
	for {
		c.setState(StateConnecting)
		established, err := session(ctx)
		if ctx.Err() != nil {
			c.setState(StateStopped)
			return nil
		}
		if why := c.rejected(established, err); why != nil {
			c.setState(StateEnrolmentRequired)
			return fmt.Errorf("%w: %w", ErrEnrolmentRequired, why)
		}
		if established >= c.o.Timings.StableAfter {
			retry.reset()
		}
		delay := retry.next()
		// The major protocol version is not supported. Only an upgrade helps, so
		// there is no reason to ask often.
		if status.Code(err) == codes.FailedPrecondition {
			delay = retry.max
		}
		message := "connection failed"
		if established > 0 {
			message = "connection lost"
		}
		c.o.Logger.Warn(message, "error", err, "connected_for", established.Round(time.Second), "retry_in", delay.Round(time.Millisecond))
		select {
		case <-ctx.Done():
			c.setState(StateStopped)
			return nil
		case <-time.After(delay):
		}
	}
}

// certificateExpiredAlert is how crypto/tls reports that the Control Plane
// refused our certificate as expired. gRPC keeps only the text.
const certificateExpiredAlert = "remote error: tls: expired certificate"

// rejected returns why retrying cannot succeed, or nil.
func (c *Client) rejected(established time.Duration, err error) error {
	if status.Code(err) == codes.Unauthenticated {
		return err
	}
	// An expired certificate fails the TLS handshake, not with a status code.
	// It is given up on only when this clock and the Control Plane agree, so
	// that neither a wrong clock nor an outage can strand the agent.
	id := c.identity.Load()
	if id != nil && established == 0 && err != nil && strings.Contains(err.Error(), certificateExpiredAlert) &&
		c.o.Now().After(id.Certificate.NotAfter) {
		return fmt.Errorf("the client certificate expired on %s: %w", id.Certificate.NotAfter.Format(time.RFC3339), err)
	}
	return nil
}

func (c *Client) setState(s State) {
	if c.state == s {
		return
	}
	c.state = s
	serverID := ""
	if id := c.identity.Load(); id != nil {
		serverID = id.ServerID
	}
	if c.o.OnState != nil {
		c.o.OnState(s, serverID)
	}
}

// session holds one stream from dialling until it ends.
func (c *Client) session(ctx context.Context) (time.Duration, error) {
	id := c.identity.Load()
	conn, err := dial(c.o.Server, identityTLS(c.host, id, c.o.Now),
		keepalive.ClientParameters{Time: c.o.Timings.KeepaliveTime, Timeout: c.o.Timings.KeepaliveTimeout})
	if err != nil {
		return 0, fmt.Errorf("prepare connection: %w", err)
	}
	defer conn.Close()
	hello := c.hello(ctx)

	// The stream outlives ctx for a moment, so that shutdown can close it.
	streamCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	stopAbort := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer stopAbort()
	handshake := time.AfterFunc(c.o.Timings.Handshake, func() { cancel(errHandshakeTimeout) })
	defer handshake.Stop()

	client := agentv1.NewAgentServiceClient(conn)
	stream, err := c.open(streamCtx, client, hello)
	if !handshake.Stop() {
		return 0, errHandshakeTimeout
	}
	if err != nil {
		return 0, err
	}
	stopAbort()

	started := c.o.Now()
	c.setState(StateConnected)
	c.o.Logger.Info("connected to the control plane", "server_id", id.ServerID)
	err = c.serve(ctx, streamCtx, cancel, client, stream)
	return c.o.Now().Sub(started), err
}

type agentStream = grpc.BidiStreamingClient[agentv1.AgentMessage, agentv1.ControlMessage]

// open starts the stream: Hello is the first message and Welcome the first
// answer.
func (c *Client) open(ctx context.Context, client agentv1.AgentServiceClient, hello *agentv1.AgentMessage) (agentStream, error) {
	stream, err := client.Connect(ctx)
	if err != nil {
		return nil, fmt.Errorf("open stream: %w", err)
	}
	// A failed Send only says the stream is over. Recv has the reason.
	sendErr := stream.Send(hello)
	msg, err := stream.Recv()
	switch {
	case err != nil:
		return nil, fmt.Errorf("open stream: %w", err)
	case sendErr != nil:
		return nil, fmt.Errorf("send hello: %w", sendErr)
	case msg.GetWelcome() == nil:
		return nil, errors.New("the control plane did not start with Welcome")
	}
	if at := msg.GetWelcome().GetServerTime(); at != nil {
		if skew := c.o.Now().Sub(at.AsTime()); skew.Abs() > 5*time.Minute {
			c.o.Logger.Warn("the system clock differs from the control plane", "skew", skew.Round(time.Second))
		}
	}
	return stream, nil
}

// serve runs an established stream. It alone sends on the stream.
func (c *Client) serve(ctx, streamCtx context.Context, cancel context.CancelCauseFunc, client agentv1.AgentServiceClient, stream agentStream) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel(nil)

	received := make(chan *agentv1.ControlMessage)
	ended := make(chan error, 1)
	wg.Go(func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				ended <- err
				return
			}
			select {
			case received <- msg:
			case <-streamCtx.Done():
				ended <- context.Cause(streamCtx)
				return
			}
		}
	})
	send := func(msg *agentv1.AgentMessage) error {
		err := stream.Send(msg)
		if err == nil {
			return nil
		}
		for {
			select {
			case <-received:
			case reason := <-ended:
				return endError(reason)
			case <-time.After(c.o.Timings.Call):
				return fmt.Errorf("send: %w", err)
			}
		}
	}

	results, err := c.o.Journal.UnackedResults()
	if err != nil {
		c.o.Logger.Error("read job journal", "error", err)
	}
	for _, result := range results {
		if err := send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobResult{JobResult: result}}); err != nil {
			return err
		}
	}
	if err := send(c.heartbeat(streamCtx)); err != nil {
		return err
	}

	var outbox <-chan *agentv1.AgentMessage
	if c.o.Handler != nil {
		outbox = c.o.Handler.Outbox()
		wg.Go(func() { c.o.Handler.Session(streamCtx, client) })
	}

	beat := time.NewTicker(c.o.Timings.Heartbeat)
	defer beat.Stop()
	renewTick := time.NewTicker(c.o.Timings.RenewCheck)
	defer renewTick.Stop()
	renewed := make(chan error, 1)
	renewing := false
	renew := func() {
		if renewing || !c.renewalDue() {
			return
		}
		renewing = true
		wg.Go(func() { renewed <- c.renew(streamCtx, client) })
	}
	renew()

	for {
		select {
		case <-ctx.Done():
			closeStream(stream, received, ended)
			return context.Cause(ctx)
		case err := <-ended:
			return endError(err)
		case msg := <-received:
			if err := c.handle(msg, send); err != nil {
				return err
			}
		case msg := <-outbox:
			if err := send(msg); err != nil {
				return err
			}
		case <-beat.C:
			if err := send(c.heartbeat(streamCtx)); err != nil {
				return err
			}
		case <-renewTick.C:
			renew()
		case err := <-renewed:
			renewing = false
			if status.Code(err) == codes.Unauthenticated {
				return err
			}
			if err != nil {
				c.o.Logger.Warn("certificate renewal failed", "error", err)
			}
		}
	}
}

func endError(err error) error {
	if errors.Is(err, io.EOF) {
		return errStreamClosed
	}
	return fmt.Errorf("stream: %w", err)
}

// closeStream ends the agent's side and gives the server a moment to finish.
func closeStream(stream agentStream, received <-chan *agentv1.ControlMessage, ended <-chan error) {
	if err := stream.CloseSend(); err != nil {
		return
	}
	timeout := time.After(2 * time.Second)
	for {
		select {
		case <-received:
		case <-ended: //nolint:errcheck // the stream is being closed, its error is moot
			return
		case <-timeout:
			return
		}
	}
}

// handle acts on one message from the Control Plane.
func (c *Client) handle(msg *agentv1.ControlMessage, send func(*agentv1.AgentMessage) error) error {
	if c.o.Handler != nil {
		switch body := msg.GetBody().(type) {
		case *agentv1.ControlMessage_JobOffer:
			c.o.Handler.Offer(body.JobOffer, c.identity.Load().ServerID)
			return nil
		case *agentv1.ControlMessage_CancelJob:
			c.o.Handler.Cancel(body.CancelJob.GetJobId())
			return nil
		case *agentv1.ControlMessage_RouteSnapshot:
			c.o.Handler.Routes(body.RouteSnapshot)
			return nil
		case *agentv1.ControlMessage_StartLogTail:
			c.o.Handler.StartTail(body.StartLogTail)
			return nil
		case *agentv1.ControlMessage_StopLogTail:
			c.o.Handler.StopTail(body.StopLogTail.GetTailId())
			return nil
		}
	}
	switch body := msg.GetBody().(type) {
	case *agentv1.ControlMessage_JobOffer:
		// Without a handler nothing can be executed.
		offer := body.JobOffer
		c.o.Logger.Info("rejected a job offer", "job_id", offer.GetJobId(), "code", "unsupported_job")
		return send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobRejected{JobRejected: &agentv1.JobRejected{
			JobId:   offer.GetJobId(),
			Code:    "unsupported_job",
			Message: "this agent version cannot execute jobs",
		}}})
	case *agentv1.ControlMessage_ResultAck:
		if err := c.o.Journal.Ack(body.ResultAck.GetJobId()); err != nil {
			c.o.Logger.Error("record result acknowledgement", "job_id", body.ResultAck.GetJobId(), "error", err)
		}
	case *agentv1.ControlMessage_RouteSnapshot:
		// Without routes there is nothing to apply, so the snapshot holds.
		// Anything else cannot be served yet.
		snapshot := body.RouteSnapshot
		applied := &agentv1.RoutesApplied{Generation: snapshot.GetGeneration()}
		if len(snapshot.GetRoutes()) > 0 {
			applied.Error = "this agent version does not manage routes"
		}
		return send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_RoutesApplied{RoutesApplied: applied}})
	case *agentv1.ControlMessage_Reconnect:
		return errPlannedReconnect
	default:
		c.o.Logger.Debug("ignored a control message", "type", fmt.Sprintf("%T", body))
	}
	return nil
}

func (c *Client) hello(ctx context.Context) *agentv1.AgentMessage {
	info := agentInfo(c.o.Info)
	if c.o.Docker != nil {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if v, err := c.o.Docker.ServerVersion(ctx); err == nil {
			info.DockerVersion = v
		} else {
			c.o.Logger.Warn("docker is unavailable", "error", err)
		}
	}
	jobs, err := c.o.Journal.Inventory()
	if err != nil {
		c.o.Logger.Error("read job journal", "error", err)
	}
	out := &agentv1.Hello{Info: info, Jobs: jobs}
	if c.o.Handler != nil {
		out.AppliedRouteGeneration = c.o.Handler.AppliedGeneration()
		out.Containers = c.o.Handler.Containers(ctx)
	}
	return &agentv1.AgentMessage{Body: &agentv1.AgentMessage_Hello{Hello: out}}
}

func (c *Client) heartbeat(ctx context.Context) *agentv1.AgentMessage {
	beat := &agentv1.Heartbeat{SampledAt: timestamppb.New(c.o.Now())}
	host, err := c.o.Sampler.Sample()
	if err != nil {
		c.o.Logger.Warn("read host metrics", "error", err)
	}
	beat.Host = host
	if c.o.Docker != nil {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		beat.DockerAvailable = c.o.Docker.Ping(ctx) == nil
		if c.o.Handler != nil && beat.DockerAvailable {
			beat.Containers = c.o.Handler.Containers(ctx)
		}
	}
	return &agentv1.AgentMessage{Body: &agentv1.AgentMessage_Heartbeat{Heartbeat: beat}}
}
