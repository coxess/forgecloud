package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/server/telemetry"
	"github.com/coxess/forgecloud/internal/shared/version"
)

type agentService struct {
	agentv1.UnimplementedAgentServiceServer
	g *Gateway
}

type connectStream = grpc.BidiStreamingServer[agentv1.AgentMessage, agentv1.ControlMessage]

// Connect runs the stream of one agent until it ends, a newer one replaces it,
// the identity is revoked or the server shuts down.
func (s *agentService) Connect(stream connectStream) (result error) {
	g := s.g
	id, ok := identityFrom(stream.Context())
	if !ok {
		return status.Error(codes.Unauthenticated, "a valid client certificate is required")
	}
	ctx, end := context.WithCancelCause(stream.Context())
	defer end(nil)
	log := g.log.With(slog.String("server_id", id.serverID.String()))

	messages := make(chan *agentv1.AgentMessage)
	received := make(chan error, 1)
	// Recv fails once this handler returns, which ends the goroutine.
	g.receivers.Go(func() {
		for {
			msg, err := stream.Recv()
			if err != nil {
				received <- err
				return
			}
			select {
			case messages <- msg:
			case <-ctx.Done():
				return
			}
		}
	})

	hello, err := g.awaitHello(ctx, messages, received)
	if err != nil {
		return err
	}
	if err := checkProtocol(hello.GetInfo()); err != nil {
		log.WarnContext(ctx, "agent refused", slog.Any("error", err))
		return err
	}

	current := newSession(id.serverID, end)
	if !g.registry.add(current) {
		return status.Error(codes.Unavailable, errShutdown.Error())
	}
	defer g.registry.remove(current)
	// A revocation between the interceptor and registration would have missed
	// this stream. From here on Disconnect reaches it.
	if err := g.welcome(ctx, stream, id, hello); err != nil {
		if ctx.Err() != nil {
			return g.closeStream(ctx, stream)
		}
		return g.statusOf(ctx, "open agent stream", err)
	}
	log.InfoContext(ctx, "agent connected", slog.String("agent_version", hello.GetInfo().GetAgentVersion()))
	defer func() {
		log.InfoContext(stream.Context(), "agent disconnected", slog.Any("reason", result))
	}()

	p := &link{serverID: id.serverID, stream: stream, routes: signed(hello.GetAppliedRouteGeneration())}
	if err := g.resume(ctx, p, hello); err != nil {
		if ctx.Err() != nil {
			return g.closeStream(ctx, stream)
		}
		return g.statusOf(ctx, "resume agent jobs", err)
	}

	expiry := time.NewTimer(id.notAfter.Sub(g.now()))
	defer expiry.Stop()
	for {
		select {
		case msg := <-messages:
			err := g.handle(ctx, p, msg)
			if ctx.Err() != nil {
				return g.closeStream(ctx, stream)
			}
			if err != nil {
				return g.statusOf(ctx, "handle agent message", err)
			}
		case <-current.wake:
			if err := g.deliver(ctx, p); err != nil && ctx.Err() == nil {
				return g.statusOf(ctx, "deliver jobs", err)
			}
		case job := <-current.cancel:
			if err := p.cancel(job.String()); err != nil {
				return err
			}
		case m := <-current.out:
			if err := p.send(m); err != nil {
				return err
			}
		case err := <-received:
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		case <-expiry.C:
			return status.Error(codes.Unavailable, "the client certificate expired, reconnect with a current one")
		case <-ctx.Done():
			return g.closeStream(ctx, stream)
		}
	}
}

// awaitHello reads the first message of a stream.
func (g *Gateway) awaitHello(ctx context.Context, messages <-chan *agentv1.AgentMessage, received <-chan error) (*agentv1.Hello, error) {
	timeout := time.NewTimer(g.helloTimeout)
	defer timeout.Stop()
	select {
	case msg := <-messages:
		if hello := msg.GetHello(); hello != nil {
			return hello, nil
		}
		return nil, status.Error(codes.InvalidArgument, "the first message must be Hello")
	case err := <-received:
		if errors.Is(err, io.EOF) {
			return nil, status.Error(codes.InvalidArgument, "the first message must be Hello")
		}
		return nil, err
	case <-timeout.C:
		return nil, status.Error(codes.DeadlineExceeded, "no Hello received")
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
}

// welcome checks the identity again, marks the server online and answers Hello.
func (g *Gateway) welcome(ctx context.Context, stream connectStream, id agentIdentity, hello *agentv1.Hello) error {
	if err := g.authenticate(ctx, id); err != nil {
		return err
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := g.servers.Connected(callCtx, id.serverID, agentInfo(hello.GetInfo()), signed(hello.GetAppliedRouteGeneration())); err != nil {
		return err
	}
	return stream.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_Welcome{Welcome: &agentv1.Welcome{
		ProtocolMinor: min(hello.GetInfo().GetProtocolMinor(), version.ProtocolMinor),
		ServerTime:    timestamppb.New(g.now()),
	}}})
}

// closeStream ends a stream for the reason its context was cancelled with.
func (g *Gateway) closeStream(ctx context.Context, stream connectStream) error {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, servers.ErrRevoked):
		return status.Error(codes.Unauthenticated, "this agent identity is no longer accepted")
	case errors.Is(cause, errReplaced):
		return status.Error(codes.Aborted, errReplaced.Error())
	case errors.Is(cause, errShutdown):
		// Best effort. The status says the same.
		_ = stream.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_Reconnect{Reconnect: &agentv1.Reconnect{}}})
		return status.Error(codes.Unavailable, errShutdown.Error())
	case errors.Is(cause, servers.ErrSilent):
		return status.Error(codes.Unavailable, servers.ErrSilent.Error())
	default:
		return status.FromContextError(ctx.Err()).Err()
	}
}

// handle acts on a message after Hello.
func (g *Gateway) handle(ctx context.Context, p *link, msg *agentv1.AgentMessage) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	serverID := p.serverID
	switch body := msg.GetBody().(type) {
	case *agentv1.AgentMessage_Heartbeat:
		var err error
		if host := body.Heartbeat.GetHost(); host != nil {
			err = g.servers.Heartbeat(ctx, serverID, sample(host))
		} else {
			err = g.servers.Alive(ctx, serverID)
		}
		if err != nil || g.work == nil {
			return err
		}
		if err := g.work.Jobs.Observed(ctx, serverID, body.Heartbeat.GetContainers()); err != nil {
			return err
		}
		// Repeats unanswered offers and picks up changes nobody announced.
		return g.deliver(ctx, p)
	case *agentv1.AgentMessage_RoutesApplied:
		applied := body.RoutesApplied
		if err := g.servers.RoutesApplied(ctx, serverID, signed(applied.GetGeneration()), applied.GetError()); err != nil {
			return err
		}
		return g.certificates(ctx, serverID, applied.GetCertificates())
	case *agentv1.AgentMessage_JobResult:
		if g.work != nil {
			return g.jobMessage(ctx, p, msg)
		}
		// Without a job queue no result can belong to a job.
		return p.send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_ResultAck{
			ResultAck: &agentv1.ResultAck{JobId: body.JobResult.GetJobId()},
		}})
	case *agentv1.AgentMessage_Hello:
		return status.Error(codes.InvalidArgument, "Hello was already received")
	default:
		if g.work != nil {
			return g.jobMessage(ctx, p, msg)
		}
		g.log.DebugContext(ctx, "agent message ignored", slog.String("server_id", serverID.String()))
		return nil
	}
}

// RenewCertificate issues a new certificate over the current identity.
func (s *agentService) RenewCertificate(ctx context.Context, req *agentv1.RenewRequest) (*agentv1.RenewResponse, error) {
	g := s.g
	id, ok := identityFrom(ctx)
	if !ok {
		return nil, status.Error(codes.Unauthenticated, "a valid client certificate is required")
	}
	if ok, wait := g.renewals.Allow(id.serverID.String()); !ok {
		return nil, status.Errorf(codes.ResourceExhausted, "too many renewals, try again in %d s", retryAfter(wait))
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	credential, err := g.servers.Renew(ctx, id.serverID, req.GetCsrDer())
	if err != nil {
		return nil, g.statusOf(ctx, "renew certificate", err)
	}
	return &agentv1.RenewResponse{
		CertificateDer: credential.CertificateDER,
		CaBundleDer:    credential.CABundleDER,
		NotAfter:       timestamppb.New(credential.Certificate.NotAfter),
	}, nil
}

func sample(h *agentv1.HostMetrics) telemetry.Sample {
	return telemetry.Sample{
		CPUPercent:       h.GetCpuPercent(),
		MemoryUsedBytes:  signed(h.GetMemoryUsedBytes()),
		MemoryTotalBytes: signed(h.GetMemoryTotalBytes()),
		DiskUsedBytes:    signed(h.GetDiskUsedBytes()),
		DiskTotalBytes:   signed(h.GetDiskTotalBytes()),
	}
}

// signed converts an unsigned value from an agent without wrapping around.
func signed(v uint64) int64 { return int64(min(v, math.MaxInt64)) }
