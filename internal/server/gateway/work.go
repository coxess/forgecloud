package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/google/uuid"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/domains"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/logs"
)

// Routes supplies the routes of a server and takes certificate reports.
type Routes interface {
	Routes(ctx context.Context, serverID uuid.UUID) ([]domains.Route, error)
	ReportCertificate(ctx context.Context, serverID uuid.UUID, hostname string, ok bool, detail string) error
}

// Work is what the gateway needs for jobs, routes and logs.
type Work struct {
	Jobs   *jobs.Dispatcher
	Routes Routes
	Logs   logs.Store
	Hub    *logs.Hub
	// ACMEEmail is sent to agents with the routes. It may be empty.
	ACMEEmail string
}

// link is the state of one open stream that job handling needs.
type link struct {
	serverID uuid.UUID
	stream   connectStream
	// routes is the generation the agent has or was last sent.
	routes int64
}

func (p *link) send(m *agentv1.ControlMessage) error { return p.stream.Send(m) }

func (p *link) cancel(jobID string) error {
	return p.send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_CancelJob{CancelJob: &agentv1.CancelJob{JobId: jobID}}})
}

// resume reconciles the jobs of an agent after Hello and sends what is due.
func (g *Gateway) resume(ctx context.Context, p *link, hello *agentv1.Hello) error {
	if g.work == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	if err := g.work.Jobs.Observed(ctx, p.serverID, hello.GetContainers()); err != nil {
		return err
	}
	reconciled, err := g.work.Jobs.Reconcile(ctx, p.serverID, hello)
	if err != nil {
		return err
	}
	for _, id := range reconciled.Cancel {
		if err := p.cancel(id); err != nil {
			return err
		}
	}
	return g.deliver(ctx, p)
}

// deliver sends a changed route snapshot and the job offers that are due.
func (g *Gateway) deliver(ctx context.Context, p *link) error {
	if g.work == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	generation, err := g.work.Jobs.RoutesGeneration(ctx, p.serverID)
	if err != nil {
		return fmt.Errorf("read route generation: %w", err)
	}
	if generation != p.routes {
		routes, err := g.work.Routes.Routes(ctx, p.serverID)
		if err != nil {
			return fmt.Errorf("read routes: %w", err)
		}
		snapshot := &agentv1.RouteSnapshot{Generation: uint64(generation), AcmeEmail: g.work.ACMEEmail}
		for _, r := range routes {
			snapshot.Routes = append(snapshot.Routes, &agentv1.Route{Hostname: r.Hostname, ApplicationId: r.ApplicationID.String()})
		}
		if err := p.send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_RouteSnapshot{RouteSnapshot: snapshot}}); err != nil {
			return err
		}
		p.routes = generation
	}
	offers, err := g.work.Jobs.Offers(ctx, p.serverID)
	// Offers already marked dispatched are sent even after a later failure.
	for _, offer := range offers {
		if err := p.send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_JobOffer{JobOffer: offer}}); err != nil {
			return err
		}
	}
	return err
}

// jobMessage handles the messages of an agent about its jobs.
func (g *Gateway) jobMessage(ctx context.Context, p *link, msg *agentv1.AgentMessage) error {
	d := g.work.Jobs
	switch body := msg.GetBody().(type) {
	case *agentv1.AgentMessage_JobAccepted:
		return d.Accepted(ctx, p.serverID, body.JobAccepted.GetJobId())
	case *agentv1.AgentMessage_JobRejected:
		return d.Rejected(ctx, p.serverID, body.JobRejected)
	case *agentv1.AgentMessage_JobProgress:
		return d.Progress(ctx, p.serverID, body.JobProgress)
	case *agentv1.AgentMessage_JobResult:
		if err := d.Result(ctx, p.serverID, body.JobResult); err != nil {
			return err
		}
		if err := p.send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_ResultAck{
			ResultAck: &agentv1.ResultAck{JobId: body.JobResult.GetJobId()},
		}}); err != nil {
			return err
		}
		return g.deliver(ctx, p)
	}
	return nil
}

func (g *Gateway) certificates(ctx context.Context, serverID uuid.UUID, states []*agentv1.CertificateState) error {
	if g.work == nil {
		return nil
	}
	for _, c := range states {
		err := g.work.Routes.ReportCertificate(ctx, serverID, c.GetHostname(), c.GetValid(), jobs.Clean(c.GetError(), 1000))
		if err != nil {
			return fmt.Errorf("record certificate state: %w", err)
		}
	}
	return nil
}

// UploadLogs stores deployment logs and passes live tails on. A batch that
// belongs to nothing is acknowledged too, so that the agent drops it.
func (s *agentService) UploadLogs(stream grpc.BidiStreamingServer[agentv1.LogBatch, agentv1.LogAck]) error {
	g := s.g
	ctx := stream.Context()
	id, ok := identityFrom(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "a valid client certificate is required")
	}
	if g.work == nil {
		return status.Error(codes.Unimplemented, "logs are not accepted")
	}
	// The job of the last batch, so that it is not read for every batch.
	var lastJob string
	var deployment uuid.UUID
	var known bool
	for {
		batch, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		lines := make([]logs.Line, len(batch.GetLines()))
		for i, l := range batch.GetLines() {
			stream := "system"
			switch l.GetStream() {
			case agentv1.LogStream_LOG_STREAM_STDOUT:
				stream = "stdout"
			case agentv1.LogStream_LOG_STREAM_STDERR:
				stream = "stderr"
			}
			lines[i] = logs.Clean(logs.Line{
				Seq: signed(batch.GetFirstSeq()) + int64(i), Stream: stream, Phase: l.GetPhase(),
				LoggedAt: l.GetLoggedAt().AsTime(), Content: l.GetContent(),
			})
		}
		ack := &agentv1.LogAck{Seq: batch.GetFirstSeq()}
		if n := len(lines); n > 0 {
			ack.Seq += uint64(n - 1)
		}
		switch source := batch.GetSource().(type) {
		case *agentv1.LogBatch_TailId:
			ack.Source = &agentv1.LogAck_TailId{TailId: source.TailId}
			if tail, err := uuid.Parse(source.TailId); err == nil {
				g.work.Hub.Feed(id.serverID, tail, lines)
			}
		case *agentv1.LogBatch_JobId:
			ack.Source = &agentv1.LogAck_JobId{JobId: source.JobId}
			callCtx, cancel := context.WithTimeout(ctx, callTimeout)
			if source.JobId != lastJob {
				deployment, known, err = g.work.Jobs.LogTarget(callCtx, id.serverID, source.JobId)
				if err == nil {
					lastJob = source.JobId
				}
			}
			if err == nil && known {
				err = g.work.Logs.Append(callCtx, deployment, lines, logs.MaxDeploymentBytes)
			}
			cancel()
			if err != nil {
				return g.statusOf(ctx, "store logs", err)
			}
			if known {
				g.work.Hub.Changed(deployment)
			}
		default:
			return status.Error(codes.InvalidArgument, "a log batch needs a job or tail ID")
		}
		if err := stream.Send(ack); err != nil {
			return err
		}
	}
}
