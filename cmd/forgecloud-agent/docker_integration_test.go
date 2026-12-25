//go:build dockerintegration

// This test kills the agent and cuts its network during deployments on a real
// Docker host. Like the rollout test it changes the host, needs root and is
// meant for a disposable CI runner (.github/workflows/runtime.yml).
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/coxess/forgecloud/internal/agent/agenttest"
	"github.com/coxess/forgecloud/internal/agent/connection"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

const helperRoot = "FC_HELPER_ROOT"

// TestHelperAgent is the agent as a process of its own, so that it can be
// killed without any chance to clean up.
func TestHelperAgent(t *testing.T) {
	root := os.Getenv(helperRoot)
	if root == "" {
		t.Skip("only run as a child of TestAgentSurvivesFailures")
	}
	a := newApp()
	a.root = root
	a.timings = connection.Timings{
		Heartbeat: time.Second, BackoffMin: 100 * time.Millisecond, BackoffMax: time.Second,
		KeepaliveTime: 10 * time.Second, KeepaliveTimeout: 2 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if code := a.main(ctx, []string{"run"}); code != 0 {
		os.Exit(code)
	}
}

type harness struct {
	t       *testing.T
	root    string
	cp      *agenttest.ControlPlane
	proxy   *agenttest.Proxy
	process *exec.Cmd
	session *agenttest.Session
	log     *os.File
	// containers is what the last heartbeat or Hello reported.
	containers []*agentv1.ContainerState
	jobs       int
}

func (h *harness) start() {
	h.t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAgent$")
	cmd.Env = append(os.Environ(), helperRoot+"="+h.root)
	cmd.Stdout, cmd.Stderr = h.log, h.log
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	h.process = cmd
	h.accept()
}

func (h *harness) accept() {
	h.t.Helper()
	h.session = h.cp.Accept(h.t, time.Minute)
	h.containers = h.session.Hello.GetContainers()
}

// kill ends the agent with SIGKILL.
func (h *harness) kill() {
	if h.process == nil {
		return
	}
	_ = h.process.Process.Kill()
	_ = h.process.Wait()
	h.process = nil
}

// await reads messages until done accepts one. A lost stream is replaced by the
// next one.
func (h *harness) await(what string, done func(*agentv1.AgentMessage) bool) {
	h.t.Helper()
	timeout := time.After(5 * time.Minute)
	for {
		select {
		case <-timeout:
			h.t.Fatalf("timed out waiting for %s", what)
		case msg, ok := <-h.session.Messages:
			if !ok {
				h.accept()
				continue
			}
			if beat := msg.GetHeartbeat(); beat != nil && beat.GetDockerAvailable() {
				h.containers = beat.GetContainers()
			}
			if done(msg) {
				return
			}
		}
	}
}

func (h *harness) offer(offer *agentv1.JobOffer) string {
	h.jobs++
	offer.JobId, offer.ServerId = fmt.Sprintf("job%d", h.jobs), "srv-1"
	if offer.NotAfter == nil {
		offer.NotAfter = timestamppb.New(time.Now().Add(10 * time.Minute))
	}
	h.session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_JobOffer{JobOffer: offer}})
	return offer.JobId
}

func (h *harness) phase(id string, phase agentv1.DeploymentPhase) {
	h.t.Helper()
	h.await(phase.String(), func(m *agentv1.AgentMessage) bool {
		if r := m.GetJobResult(); r.GetJobId() == id {
			h.t.Fatalf("%s ended before %s: %v", id, phase, r)
		}
		p := m.GetJobProgress()
		return p.GetJobId() == id && p.GetPhase() == phase
	})
}

func (h *harness) result(id string) (result *agentv1.JobResult) {
	h.t.Helper()
	h.await("the result of "+id, func(m *agentv1.AgentMessage) bool {
		if r := m.GetJobRejected(); r.GetJobId() == id {
			h.t.Fatalf("%s rejected: %v", id, r)
		}
		result = m.GetJobResult()
		return result.GetJobId() == id
	})
	h.session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_ResultAck{ResultAck: &agentv1.ResultAck{JobId: id}}})
	h.t.Log(id, result.GetOutcome(), result.GetErrorCode(), result.GetErrorMessage(), result.GetWarnings())
	return result
}

func (h *harness) succeed(offer *agentv1.JobOffer) {
	h.t.Helper()
	if r := h.result(h.offer(offer)); r.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED || len(r.GetWarnings()) > 0 {
		h.t.Fatal("the job did not succeed cleanly")
	}
}

// status waits for a heartbeat that reports the application so.
func (h *harness) status(want agentv1.ApplicationStatus) {
	h.t.Helper()
	h.containers = nil
	h.await("status "+want.String(), func(*agentv1.AgentMessage) bool {
		return len(h.containers) == 1 && h.containers[0].GetStatus() == want
	})
}

func shell(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// serving requires that the only containers on the host are Caddy and the one
// of the deployment, that it runs and that the upstream file names it. An empty
// deployment means no application container at all.
func (h *harness) serving(deployment string) {
	h.t.Helper()
	got := strings.Fields(shell(h.t, "", "docker", "ps", "-a", "--format", "{{.Names}}:{{.State}}"))
	got = slices.DeleteFunc(got, func(s string) bool { return strings.HasPrefix(s, "forgecloud-caddy:") })
	var want []string
	if deployment != "" {
		want = []string{"fc-" + deployment + ":running"}
	}
	if !slices.Equal(got, want) {
		h.t.Fatalf("containers %v, want %v", got, want)
	}
	state := filepath.Join(h.root, stateDir)
	raw, err := os.ReadFile(filepath.Join(state, "state.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var file struct {
		Apps map[string]struct {
			Active, Pending *struct {
				ID string `json:"deployment_id"`
			}
		}
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		h.t.Fatal(err)
	}
	app := file.Apps["app1"]
	if app.Pending != nil || (deployment != "" && (app.Active == nil || app.Active.ID != deployment)) {
		h.t.Fatalf("state %s", raw)
	}
	if deployment != "" {
		upstream, err := os.ReadFile(filepath.Join(state, "upstreams", "app1"))
		if err != nil || string(upstream) != "fc-"+deployment+":8080" {
			h.t.Fatalf("upstream %q %v", upstream, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(state, "work", "job*")); len(left) > 0 {
		h.t.Fatalf("workspaces left %v", left)
	}
}

func deployment(id, image string) *agentv1.JobOffer {
	return &agentv1.JobOffer{Spec: &agentv1.JobOffer_Deploy{Deploy: &agentv1.DeploySpec{
		DeploymentId: id, ApplicationId: "app1", ProjectId: "proj1", ApplicationSlug: "web",
		Type: agentv1.DeploymentType_DEPLOYMENT_TYPE_REDEPLOY, ImageId: image,
		Runtime: &agentv1.RuntimeSpec{
			ContainerPort: 8080, HealthPath: "/",
			Volumes: []*agentv1.VolumeMount{{VolumeId: "vol1", MountPath: "/data"}},
		},
	}}}
}

func TestAgentSurvivesFailures(t *testing.T) {
	log, err := os.Create(filepath.Join(t.TempDir(), "agent.log"))
	if err != nil {
		t.Fatal(err)
	}
	cp := agenttest.New(t)
	h := &harness{t: t, root: t.TempDir(), cp: cp, proxy: agenttest.NewProxy(t, cp.Addr), log: log}
	enroller, _, stderr := testApp(t)
	enroller.root = h.root
	token := tokenFile(t, cp.AddToken("srv-1"), 0o600)
	if code := exit(t, enroller, "enroll", "--server", h.proxy.Addr, "--ca-pin", cp.Pin, "--token-file", token); code != 0 {
		t.Fatal(stderr)
	}
	t.Cleanup(func() {
		h.kill()
		if t.Failed() {
			agentLog, _ := os.ReadFile(log.Name())
			out, _ := exec.Command("sh", "-c", "docker ps -a; docker volume ls").CombinedOutput()
			t.Logf("%s\n%s", agentLog, out)
		}
		_ = exec.Command("sh", "-c", "docker rm -f $(docker ps -aq --filter label=forgecloud.managed=true)").Run()
		_ = exec.Command("sh", "-c", "docker network rm $(docker network ls -q --filter label=forgecloud.managed=true)").Run()
		_ = exec.Command("sh", "-c", "docker volume rm fc-vol-vol1 forgecloud-cache-app1").Run()
	})

	// Slow to become healthy, so that a failure can hit the verification.
	image := func(version, run string) string {
		dockerfile := fmt.Sprintf("FROM busybox:1.37\nRUN mkdir /www && echo %s > /www/index.html\n"+
			`CMD trap 'exit 0' TERM; %s & wait`+"\n", version, run)
		return shell(t, dockerfile, "docker", "build", "-q", "-")
	}
	const serve = "{ sleep 5; exec httpd -f -p $PORT -h /www; }"
	v1, v2, silent := image("v1", serve), image("v2", serve), image("bad", "sleep 600")
	crashes := image("crash", "echo half-written > /data/crash; exit 3")

	const (
		preparing = agentv1.DeploymentPhase_DEPLOYMENT_PHASE_PREPARING
		starting  = agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING
		verifying = agentv1.DeploymentPhase_DEPLOYMENT_PHASE_VERIFYING
		routing   = agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING
		building  = agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING
	)
	interrupted := func(id string, offer *agentv1.JobOffer, phase agentv1.DeploymentPhase) *agentv1.JobResult {
		t.Helper()
		t.Logf("kill the agent during %s of %s", phase, id)
		job := h.offer(offer)
		h.phase(job, phase)
		if phase == building {
			// Once the commit is known the source is fetched and the
			// builder is about to run.
			h.await("the commit", func(m *agentv1.AgentMessage) bool { return m.GetJobProgress().GetCommitSha() != "" })
			time.Sleep(3 * time.Second)
		}
		h.kill()
		h.start()
		return h.result(job)
	}
	wantInterrupted := func(r *agentv1.JobResult) {
		t.Helper()
		if r.GetErrorCode() != "agent_interrupted" {
			t.Fatal("want agent_interrupted")
		}
	}

	h.start()
	// The very first deployment leaves nothing behind.
	wantInterrupted(interrupted("first", deployment("first", v1), verifying))
	h.serving("")

	h.succeed(deployment("d1", v1))
	h.serving("d1")
	shell(t, "", "docker", "exec", "fc-d1", "sh", "-c", "echo precious > /data/marker")
	intact := func() {
		t.Helper()
		name := shell(t, "", "docker", "ps", "--filter", "label=forgecloud.application_id=app1", "--format", "{{.Names}}")
		if got := shell(t, "", "docker", "exec", name, "cat", "/data/marker"); got != "precious" {
			t.Fatalf("volume holds %q", got)
		}
	}

	for _, phase := range []agentv1.DeploymentPhase{starting, verifying} {
		id := "kill" + fmt.Sprint(int(phase))
		wantInterrupted(interrupted(id, deployment(id, v2), phase))
		h.serving("d1")
		intact()
	}
	// The kill races with the switch: either end is right, if it is consistent.
	active := "d1"
	if r := interrupted("d2", deployment("d2", v2), routing); r.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED {
		active = "d2"
	} else {
		wantInterrupted(r)
	}
	h.serving(active)
	intact()

	// A cut connection does not disturb the deployment, and the result arrives.
	for _, phase := range []agentv1.DeploymentPhase{preparing, starting, verifying, routing} {
		id := "cut" + fmt.Sprint(int(phase))
		t.Logf("cut the network during %s of %s", phase, id)
		job := h.offer(deployment(id, v1))
		h.phase(job, phase)
		h.proxy.Cut()
		h.proxy.Reset()
		time.Sleep(15 * time.Second)
		h.proxy.Restore()
		if r := h.result(job); r.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED {
			t.Fatal("the deployment failed")
		}
		h.serving(id)
		intact()
		active = id
	}

	// Cancel and deadline during verification of a stop-first rollout.
	job := h.offer(deployment("cancel", silent))
	h.phase(job, verifying)
	h.session.Send(&agentv1.ControlMessage{Body: &agentv1.ControlMessage_CancelJob{CancelJob: &agentv1.CancelJob{JobId: job}}})
	if r := h.result(job); r.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_CANCELLED {
		t.Fatal("want cancelled")
	}
	h.serving(active)
	intact()
	// Versions that fail by themselves, after the old one was stopped for them.
	unhealthy := deployment("unhealthy", silent)
	unhealthy.GetDeploy().Runtime.HealthTimeoutSeconds = 6
	for code, offer := range map[string]*agentv1.JobOffer{
		"container_exited": deployment("crash", crashes), "health_check_timeout": unhealthy,
	} {
		if r := h.result(h.offer(offer)); r.GetErrorCode() != code {
			t.Fatal("want", code)
		}
		h.serving(active)
		intact()
	}
	late := deployment("late", silent)
	late.NotAfter = timestamppb.New(time.Now().Add(8 * time.Second))
	if r := h.result(h.offer(late)); r.GetErrorCode() != "deadline_exceeded" {
		t.Fatal("want deadline_exceeded")
	}
	h.serving(active)
	intact()
	if r := h.result(h.offer(deployment("gone", "sha256:"+strings.Repeat("0", 64)))); r.GetErrorCode() != "image_not_available" {
		t.Fatal("want image_not_available")
	}
	h.serving(active)

	if repo := os.Getenv("FC_GIT_URL"); repo != "" {
		build := func(id string) *agentv1.JobOffer {
			offer := deployment(id, "")
			spec := offer.GetDeploy()
			spec.Type = agentv1.DeploymentType_DEPLOYMENT_TYPE_BUILD
			spec.Source = &agentv1.GitSource{Url: repo, Branch: os.Getenv("FC_GIT_BRANCH"), ContextDir: "test/e2e/fixtures/app", DockerfilePath: "Dockerfile"}
			return offer
		}
		wantInterrupted(interrupted("build1", build("build1"), building))
		h.serving(active)
		job := h.offer(build("build2"))
		h.phase(job, building)
		h.proxy.Cut()
		h.proxy.Reset()
		time.Sleep(15 * time.Second)
		h.proxy.Restore()
		if r := h.result(job); r.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED {
			t.Fatal("the build deployment failed")
		}
		active = "build2"
		h.serving(active)
	}

	// Lifecycle. A stopped application stays stopped over an agent restart.
	stop := &agentv1.JobOffer{Spec: &agentv1.JobOffer_Stop{Stop: &agentv1.StopSpec{ApplicationId: "app1"}}}
	h.succeed(stop)
	h.kill()
	h.start()
	h.status(agentv1.ApplicationStatus_APPLICATION_STATUS_STOPPED)
	h.succeed(&agentv1.JobOffer{Spec: &agentv1.JobOffer_Start{Start: &agentv1.StartSpec{ApplicationId: "app1"}}})
	h.status(agentv1.ApplicationStatus_APPLICATION_STATUS_RUNNING)
	h.succeed(&agentv1.JobOffer{Spec: &agentv1.JobOffer_Restart{Restart: &agentv1.RestartSpec{ApplicationId: "app1"}}})
	h.serving(active)

	removeVolume := func() *agentv1.JobOffer {
		return &agentv1.JobOffer{Spec: &agentv1.JobOffer_RemoveVolume{RemoveVolume: &agentv1.RemoveVolumeSpec{ApplicationId: "app1", VolumeId: "vol1"}}}
	}
	if r := h.result(h.offer(removeVolume())); r.GetOutcome() != agentv1.JobOutcome_JOB_OUTCOME_FAILED {
		t.Fatal("removed the volume of a running application")
	}
	h.succeed(&agentv1.JobOffer{Spec: &agentv1.JobOffer_Stop{Stop: &agentv1.StopSpec{ApplicationId: "app1"}}})
	// Twice: the server may ask again for what is already gone.
	h.succeed(removeVolume())
	h.succeed(removeVolume())
	if got := shell(t, "", "docker", "volume", "ls", "-q"); strings.Contains(got, "fc-vol-vol1") {
		t.Fatal("the volume was kept:", got)
	}
	for range 2 {
		h.succeed(&agentv1.JobOffer{Spec: &agentv1.JobOffer_RemoveApplication{RemoveApplication: &agentv1.RemoveApplicationSpec{ApplicationId: "app1"}}})
	}
	h.serving("")
	if got := shell(t, "", "docker", "volume", "ls", "-q"); strings.Contains(got, "forgecloud-cache-app1") {
		t.Fatal("the build cache was kept")
	}
}
