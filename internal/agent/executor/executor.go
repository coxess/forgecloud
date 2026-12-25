// Package executor runs job offers once each, reports their progress and
// recovers them after a restart. See
// docs/02-architecture/remote-agent.md#job-execution.
package executor

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coxess/forgecloud/internal/agent/build"
	"github.com/coxess/forgecloud/internal/agent/jobs"
	"github.com/coxess/forgecloud/internal/agent/logship"
	"github.com/coxess/forgecloud/internal/agent/policy"
	"github.com/coxess/forgecloud/internal/agent/router"
	"github.com/coxess/forgecloud/internal/agent/runtime"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Runtime is what jobs do to containers. *runtime.Runtime implements it.
type Runtime interface {
	Check(spec *agentv1.DeploySpec) error
	Deploy(ctx context.Context, spec *agentv1.DeploySpec, image string, report runtime.Reporter) ([]string, error)
	Start(ctx context.Context, app string) error
	Stop(ctx context.Context, app string) error
	Restart(ctx context.Context, app string) error
	RemoveApplication(ctx context.Context, app string, volumeIDs []string) error
	RemoveVolume(ctx context.Context, app, volumeID string) error
	Recover(ctx context.Context, app, deployment string) (bool, []string, error)
	Tail(ctx context.Context, app string, lines int, stdout, stderr io.Writer) error
	Containers(ctx context.Context) []*agentv1.ContainerState
}

// Options configure an Executor.
type Options struct {
	Journal *jobs.Journal
	Runtime Runtime
	Builder build.Builder
	Router  *router.Router
	Logs    *logship.Shipper
	Policy  policy.Policy
	Logger  *slog.Logger
	// RecoverRetry is 5 s when zero.
	RecoverRetry time.Duration
	// LogFlush is how long a result waits for the log to be acknowledged, 10 s
	// when zero.
	LogFlush time.Duration
}

// routeRefresh is how often routes are retried and certificates probed again.
const routeRefresh = 30 * time.Second

var (
	errCancelled = errors.New("cancelled by a user")
	errShutdown  = errors.New("the agent is stopping")
)

type job struct {
	cancel    context.CancelCauseFunc
	committed bool // cancellation is refused
}

// Executor runs jobs. It is the connection's handler.
type Executor struct {
	o      Options
	ctx    context.Context
	stop   context.CancelCauseFunc
	out    chan *agentv1.AgentMessage
	routes chan *agentv1.RouteSnapshot
	wg     sync.WaitGroup

	mu      sync.Mutex
	running map[string]*job
	apps    map[string]chan struct{} // one job per application at a time
	tails   map[string]context.CancelFunc
}

// New returns an Executor. Call Recover before connecting and Close at the end.
func New(o Options) *Executor {
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.RecoverRetry <= 0 {
		o.RecoverRetry = 5 * time.Second
	}
	if o.LogFlush <= 0 {
		o.LogFlush = 10 * time.Second
	}
	ctx, stop := context.WithCancelCause(context.Background())
	e := &Executor{
		o: o, ctx: ctx, stop: stop,
		out:     make(chan *agentv1.AgentMessage, 256),
		routes:  make(chan *agentv1.RouteSnapshot, 1),
		running: map[string]*job{}, apps: map[string]chan struct{}{}, tails: map[string]context.CancelFunc{},
	}
	e.wg.Go(e.applyRoutes)
	return e
}

// Close interrupts running jobs, which the next start recovers.
func (e *Executor) Close() {
	e.stop(errShutdown)
	e.wg.Wait()
}

// Outbox carries the messages to send to the Control Plane.
func (e *Executor) Outbox() <-chan *agentv1.AgentMessage { return e.out }

// Containers reports application containers for heartbeats.
func (e *Executor) Containers(ctx context.Context) []*agentv1.ContainerState {
	return e.o.Runtime.Containers(ctx)
}

// AppliedGeneration is the route generation in force.
func (e *Executor) AppliedGeneration() uint64 { return e.o.Router.Generation() }

// send never blocks. A lost result is sent again after reconnecting, a lost
// acceptance is asked for again and lost progress does not matter.
func (e *Executor) send(msg *agentv1.AgentMessage) {
	select {
	case e.out <- msg:
	default:
		e.o.Logger.Warn("dropped a message to the control plane, the queue is full")
	}
}

func (e *Executor) accepted(id string) {
	e.send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobAccepted{JobAccepted: &agentv1.JobAccepted{JobId: id}}})
}

func (e *Executor) reject(id, code, message string) {
	e.o.Logger.Warn("rejected a job offer", "job_id", id, "code", code, "reason", message)
	e.send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobRejected{JobRejected: &agentv1.JobRejected{JobId: id, Code: code, Message: message}}})
}

func (e *Executor) sendResult(result *agentv1.JobResult) {
	e.send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobResult{JobResult: result}})
}

func (e *Executor) finish(result *agentv1.JobResult) {
	if err := e.o.Journal.Finish(result); err != nil {
		e.o.Logger.Error("record job result", "job_id", result.GetJobId(), "error", err)
	}
	e.sendResult(result)
}

// Offer checks an offer, journals it, accepts it and runs it. A job ID seen
// before is never run again.
func (e *Executor) Offer(offer *agentv1.JobOffer, serverID string) {
	id := offer.GetJobId()
	if offer.GetServerId() != serverID {
		e.reject(id, runtime.CodePolicy, "the offer is for another server")
		return
	}
	if stored, err := e.o.Journal.Get(id); err == nil {
		e.repeat(stored)
		return
	} else if !errors.Is(err, jobs.ErrUnknownJob) {
		e.reject(id, "journal_error", "the job journal cannot be read")
		return
	}
	if at := offer.GetNotAfter(); at != nil && !at.AsTime().After(time.Now()) {
		e.reject(id, "expired", "the offer has expired")
		return
	}
	app, code, err := e.check(offer)
	if err != nil {
		e.reject(id, code, err.Error())
		return
	}
	entry, seen, err := e.o.Journal.Accept(offer)
	if err != nil {
		e.reject(id, "journal_error", err.Error())
		return
	}
	if seen {
		e.repeat(entry)
		return
	}
	ctx, cancel := context.WithCancelCause(e.ctx)
	j := &job{cancel: cancel}
	e.mu.Lock()
	e.running[id] = j
	e.mu.Unlock()
	lock := e.lock(app)
	e.accepted(id)
	e.wg.Go(func() { e.run(ctx, j, lock, offer) })
}

// repeat answers an offer of a job already journaled.
func (e *Executor) repeat(entry jobs.Entry) {
	if entry.Result == nil {
		e.accepted(entry.JobID)
		return
	}
	results, err := e.o.Journal.UnackedResults()
	if err != nil {
		e.o.Logger.Error("read job journal", "error", err)
	}
	for _, r := range results {
		if r.GetJobId() == entry.JobID {
			e.sendResult(r)
		}
	}
}

// check validates an offer against its schema and the local policy.
func (e *Executor) check(offer *agentv1.JobOffer) (app, code string, err error) {
	switch spec := offer.GetSpec().(type) {
	case *agentv1.JobOffer_Deploy:
		d := spec.Deploy
		if err := e.o.Runtime.Check(d); err != nil {
			return "", runtime.CodePolicy, err
		}
		switch d.GetType() {
		case agentv1.DeploymentType_DEPLOYMENT_TYPE_BUILD:
			u, err := url.Parse(d.GetSource().GetUrl())
			if err != nil || u.Scheme != "https" || u.User != nil || !e.o.Policy.AllowsGitHost(u.Hostname()) {
				return "", runtime.CodePolicy, errors.New("this Git URL is not allowed on this server")
			}
		case agentv1.DeploymentType_DEPLOYMENT_TYPE_REDEPLOY, agentv1.DeploymentType_DEPLOYMENT_TYPE_ROLLBACK:
			if !strings.HasPrefix(d.GetImageId(), "sha256:") {
				return "", runtime.CodePolicy, errors.New("an image ID is required")
			}
		default:
			return "", "unsupported_job", errors.New("unknown deployment type")
		}
		return d.GetApplicationId(), "", nil
	case *agentv1.JobOffer_Start:
		return spec.Start.GetApplicationId(), "", nil
	case *agentv1.JobOffer_Stop:
		return spec.Stop.GetApplicationId(), "", nil
	case *agentv1.JobOffer_Restart:
		return spec.Restart.GetApplicationId(), "", nil
	case *agentv1.JobOffer_RemoveApplication:
		return spec.RemoveApplication.GetApplicationId(), "", nil
	case *agentv1.JobOffer_RemoveVolume:
		return spec.RemoveVolume.GetApplicationId(), "", nil
	}
	return "", "unsupported_job", errors.New("this agent version cannot execute this job")
}

// Cancel stops a job unless it is already switching traffic.
func (e *Executor) Cancel(jobID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if j := e.running[jobID]; j != nil && !j.committed {
		j.cancel(errCancelled)
	}
}

func (e *Executor) run(ctx context.Context, j *job, lock chan struct{}, offer *agentv1.JobOffer) {
	id := offer.GetJobId()
	defer func() {
		j.cancel(nil)
		e.mu.Lock()
		delete(e.running, id)
		e.mu.Unlock()
	}()
	if at := offer.GetNotAfter(); at != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, at.AsTime())
		defer cancel()
	}
	result := &agentv1.JobResult{JobId: id}
	var err error
	select {
	case <-ctx.Done():
		err = context.Cause(ctx)
	case lock <- struct{}{}:
		defer func() { <-lock }()
		err = e.handle(ctx, j, offer, result)
	}
	// An interrupted job is left unfinished, for the next start to recover.
	if err != nil && errors.Is(context.Cause(e.ctx), errShutdown) {
		return
	}
	var buildErr *build.Error
	var runErr *runtime.Error
	switch {
	case err == nil:
		result.Outcome = agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED
	case errors.Is(context.Cause(ctx), errCancelled):
		result.Outcome = agentv1.JobOutcome_JOB_OUTCOME_CANCELLED
	default:
		result.Outcome = agentv1.JobOutcome_JOB_OUTCOME_FAILED
		result.ErrorCode, result.ErrorMessage = "internal_error", err.Error()
		switch {
		case errors.Is(context.Cause(ctx), context.DeadlineExceeded):
			result.ErrorCode = "deadline_exceeded"
		case errors.As(err, &buildErr):
			result.ErrorCode, result.ErrorMessage = buildErr.Code, buildErr.Message
		case errors.As(err, &runErr):
			result.ErrorCode = runErr.Code
		}
	}
	result.ErrorMessage = scrub(offer, result.ErrorMessage)
	for i := range result.Warnings {
		result.Warnings[i] = scrub(offer, result.Warnings[i])
	}
	e.finish(result)
}

func (e *Executor) handle(ctx context.Context, j *job, offer *agentv1.JobOffer, result *agentv1.JobResult) error {
	switch spec := offer.GetSpec().(type) {
	case *agentv1.JobOffer_Deploy:
		return e.deploy(ctx, j, offer, result)
	case *agentv1.JobOffer_Start:
		return e.o.Runtime.Start(ctx, spec.Start.GetApplicationId())
	case *agentv1.JobOffer_Stop:
		return e.o.Runtime.Stop(ctx, spec.Stop.GetApplicationId())
	case *agentv1.JobOffer_Restart:
		return e.o.Runtime.Restart(ctx, spec.Restart.GetApplicationId())
	case *agentv1.JobOffer_RemoveApplication:
		r := spec.RemoveApplication
		var volumes []string
		if r.GetDeleteVolumes() {
			volumes = r.GetVolumeIds()
		}
		return e.o.Runtime.RemoveApplication(ctx, r.GetApplicationId(), volumes)
	case *agentv1.JobOffer_RemoveVolume:
		return e.o.Runtime.RemoveVolume(ctx, spec.RemoveVolume.GetApplicationId(), spec.RemoveVolume.GetVolumeId())
	}
	return errors.New("unsupported job")
}

func secrets(offer *agentv1.JobOffer) []string {
	d := offer.GetDeploy()
	out := []string{d.GetSource().GetToken()}
	for _, v := range d.GetRuntime().GetEnv() {
		out = append(out, v.GetValue())
	}
	return out
}

func scrub(offer *agentv1.JobOffer, text string) string {
	for _, s := range secrets(offer) {
		if len(s) >= 4 {
			text = strings.ReplaceAll(text, s, "***")
		}
	}
	return text
}

// reporter journals and reports the phases of one deployment.
type reporter struct {
	e      *Executor
	ctx    context.Context
	job    *job
	id     string
	commit string
	log    *logship.Log
}

func (r *reporter) Phase(phase agentv1.DeploymentPhase) error {
	r.e.mu.Lock()
	err := context.Cause(r.ctx)
	if err == nil && phase == agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING {
		r.job.committed = true
	}
	r.e.mu.Unlock()
	if err != nil {
		return err
	}
	// The journal is written before the phase is reported.
	if err := r.e.o.Journal.SetPhase(r.id, phase, r.commit); err != nil {
		return err
	}
	r.log.SetPhase(strings.ToLower(strings.TrimPrefix(phase.String(), "DEPLOYMENT_PHASE_")))
	r.progress(phase)
	return nil
}

func (r *reporter) progress(phase agentv1.DeploymentPhase) {
	r.e.send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_JobProgress{JobProgress: &agentv1.JobProgress{
		JobId: r.id, Phase: phase, CommitSha: r.commit,
	}}})
}

func (r *reporter) System(message string) { r.log.System(message) }

func (r *reporter) Output(stream agentv1.LogStream) io.Writer { return r.log.Writer(stream) }

func (e *Executor) deploy(ctx context.Context, j *job, offer *agentv1.JobOffer, result *agentv1.JobResult) (err error) {
	spec := offer.GetDeploy()
	log := e.o.Logs.Job(ctx, result.GetJobId(), secrets(offer))
	// Runs after the last line, and before the result is recorded and sent.
	defer func() {
		flush, cancel := context.WithTimeout(e.ctx, e.o.LogFlush)
		defer cancel()
		if err := log.Flush(flush); err != nil && e.ctx.Err() == nil {
			e.o.Logger.Warn("the log is not complete yet", "job_id", result.GetJobId(), "error", err)
		}
		log.Close()
	}()
	report := &reporter{e: e, ctx: ctx, job: j, id: result.GetJobId(), log: log}
	defer func() {
		if err != nil {
			log.System("deployment failed: " + log.Scrub(err.Error()))
		}
	}()
	if err := report.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_PREPARING); err != nil {
		return err
	}
	image := spec.GetImageId()
	if spec.GetType() == agentv1.DeploymentType_DEPLOYMENT_TYPE_BUILD {
		if err := report.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING); err != nil {
			return err
		}
		built, err := e.build(ctx, spec, report)
		result.CommitSha = report.commit
		if err != nil {
			return err
		}
		image, result.CommitSha = built.ImageID, built.CommitSHA
	}
	result.ImageId = image
	result.Warnings, err = e.o.Runtime.Deploy(ctx, spec, image, report)
	return err
}

// build runs the builder, which removes its own containers and workspace.
func (e *Executor) build(ctx context.Context, spec *agentv1.DeploySpec, report *reporter) (build.Result, error) {
	source := spec.GetSource()
	out := report.log.Writer(agentv1.LogStream_LOG_STREAM_STDOUT)
	defer out.Close()
	req := build.Request{
		JobID: report.id, DeploymentID: spec.GetDeploymentId(), ApplicationID: spec.GetApplicationId(),
		RepoURL: source.GetUrl(), Branch: source.GetBranch(),
		ContextDir: source.GetContextDir(), DockerfilePath: source.GetDockerfilePath(),
		Secrets: map[string][]byte{}, Log: out,
		OnCommit: func(sha string) {
			report.commit = sha
			if err := e.o.Journal.SetPhase(report.id, agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING, sha); err != nil {
				e.o.Logger.Error("record commit", "job_id", report.id, "error", err)
			}
			report.progress(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING)
		},
	}
	if source.GetToken() != "" {
		req.Credential = &build.Credential{Username: source.GetUsername(), Password: []byte(source.GetToken())}
	}
	for _, v := range spec.GetRuntime().GetEnv() {
		if v.GetAvailableAtBuild() {
			req.Secrets[v.GetKey()] = []byte(v.GetValue())
		}
	}
	return e.o.Builder.Build(ctx, req)
}

// Recovery that fails, for example because Docker does not answer yet, is
// tried again this often before the job is reported as it stands.
const recoverAttempts = 60

// Recover ends every job that was running when the agent stopped. Nothing is
// resumed. Call it before connecting. An application whose containers cannot be
// cleaned up yet takes no other job until they are.
func (e *Executor) Recover(ctx context.Context) {
	entries, err := e.o.Journal.Unfinished()
	if err != nil {
		e.o.Logger.Error("read job journal", "error", err)
	}
	later := map[string][]jobs.Entry{}
	for _, entry := range entries {
		app := entry.ApplicationID
		if len(later[app]) > 0 || !e.recover(ctx, entry, false) {
			later[app] = append(later[app], entry)
		}
	}
	for app, entries := range later {
		lock := e.lock(app)
		lock <- struct{}{}
		e.wg.Go(func() {
			defer func() { <-lock }()
			for _, entry := range entries {
				for attempt := 1; ; attempt++ {
					select {
					case <-e.ctx.Done():
						return
					case <-time.After(e.o.RecoverRetry):
					}
					if e.recover(e.ctx, entry, attempt >= recoverAttempts) {
						break
					}
				}
			}
		})
	}
}

// recover finishes one interrupted job, unless its cleanup failed and last is
// not set.
func (e *Executor) recover(ctx context.Context, entry jobs.Entry, last bool) bool {
	result := &agentv1.JobResult{
		JobId: entry.JobID, CommitSha: entry.CommitSHA,
		Outcome: agentv1.JobOutcome_JOB_OUTCOME_FAILED, ErrorCode: "agent_interrupted",
		ErrorMessage: "the agent restarted while this job was running",
	}
	if entry.Kind == jobs.KindDeploy && touchedContainers(entry.Phase) {
		switched, warnings, err := e.o.Runtime.Recover(ctx, entry.ApplicationID, entry.DeploymentID)
		if err != nil {
			e.o.Logger.Error("recover deployment", "job_id", entry.JobID, "error", err)
			if !last {
				return false
			}
		}
		if switched {
			result.Outcome, result.ErrorCode, result.ErrorMessage = agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED, "", ""
			result.Warnings = warnings
		}
	}
	e.finish(result)
	return true
}

// touchedContainers is false for a job that was queued or still building, which
// has nothing to undo and must not disturb another job's switch.
func touchedContainers(phase string) bool {
	switch agentv1.DeploymentPhase(agentv1.DeploymentPhase_value[phase]) {
	case agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING, agentv1.DeploymentPhase_DEPLOYMENT_PHASE_VERIFYING, agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING:
		return true
	}
	return false
}

// lock returns the lock that lets one job at a time act on an application.
func (e *Executor) lock(app string) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.apps[app] == nil {
		e.apps[app] = make(chan struct{}, 1)
	}
	return e.apps[app]
}

// Routes applies the newest snapshot in the background.
func (e *Executor) Routes(s *agentv1.RouteSnapshot) {
	for {
		select {
		case e.routes <- s:
			return
		default:
		}
		select {
		case held := <-e.routes:
			if held.GetGeneration() > s.GetGeneration() {
				s = held
			}
		default:
		}
	}
}

func (e *Executor) applyRoutes() {
	refresh := time.NewTicker(routeRefresh)
	defer refresh.Stop()
	for {
		var applied *agentv1.RoutesApplied
		select {
		case <-e.ctx.Done():
			return
		case s := <-e.routes:
			applied = e.o.Router.Apply(e.ctx, s)
		case <-refresh.C:
			applied = e.o.Router.Refresh(e.ctx)
		}
		if applied != nil {
			e.send(&agentv1.AgentMessage{Body: &agentv1.AgentMessage_RoutesApplied{RoutesApplied: applied}})
		}
	}
}

// StartTail follows an application's output until StopTail or a lost stream.
func (e *Executor) StartTail(msg *agentv1.StartLogTail) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.tails[msg.GetTailId()]; ok {
		return
	}
	ctx, cancel := context.WithCancel(e.ctx)
	e.tails[msg.GetTailId()] = cancel
	log := e.o.Logs.Tail(ctx, msg.GetTailId())
	e.wg.Go(func() {
		out, errOut := log.Writer(agentv1.LogStream_LOG_STREAM_STDOUT), log.Writer(agentv1.LogStream_LOG_STREAM_STDERR)
		if err := e.o.Runtime.Tail(ctx, msg.GetApplicationId(), int(msg.GetTailLines()), out, errOut); err != nil && ctx.Err() == nil {
			log.System("cannot read the logs: " + err.Error())
		}
		_, _ = out.Close(), errOut.Close()
		<-ctx.Done() // the lines stay until StopTail
		log.Close()
	})
}

// StopTail ends a tail.
func (e *Executor) StopTail(tailID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if cancel := e.tails[tailID]; cancel != nil {
		cancel()
		delete(e.tails, tailID)
	}
}

// Session uploads logs over the connection until ctx ends with it.
func (e *Executor) Session(ctx context.Context, client agentv1.AgentServiceClient) {
	e.o.Logs.Run(ctx, client)
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, cancel := range e.tails {
		cancel()
		delete(e.tails, id)
	}
}
