package httpapi

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/gateway"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/jobs/jobstest"
	"github.com/coxess/forgecloud/internal/server/secrets"
)

func (e *env) withDeployments(o *Options, box *secrets.Box) {
	e.queue = jobstest.New()
	o.Deployments = deployments.NewService(e.queue, e.queue, o.Applications, gateway.NewRegistry(), box,
		audit.NewRecorder(e.audit, slog.New(slog.DiscardHandler)), slog.New(slog.DiscardHandler), e.clock.Now)
}

// volumeID is the volume of the fixture application.
var volumeID = uuid.New()

// deployable makes the application of a fixture known to the job store and,
// for operations on a deployment, queues one.
func (e *env) deployable(admin string, f fixture, server uuid.UUID, operation string) uuid.UUID {
	e.t.Helper()
	if f.application == uuid.Nil {
		return uuid.Nil
	}
	app := jobs.App{ProjectID: f.project, ServerID: server}
	switch operation {
	case "StartApplication", "StopApplication", "RestartApplication":
		app.ActiveDeploymentID, app.ObservedStatus = uuid.NullUUID{UUID: uuid.New(), Valid: true}, jobs.StatusRunning
	case "DeleteVolume":
		app.ObservedStatus = jobs.StatusStopped
		e.queue.AppVolumes[f.application] = []jobs.Volume{{ID: volumeID, ApplicationID: f.application, Name: "data", MountPath: "/data"}}
	}
	e.queue.Apps[f.application] = app
	if !strings.Contains(operation, "Deployment") || operation == "CreateDeployment" {
		return uuid.Nil
	}
	res := e.post(admin, "/applications/"+f.application.String()+"/deployments", map[string]any{"type": "build"}, 202)
	return decode[apiv1.Deployment](e.t, res).Id
}

func TestDeploymentEndpoints(t *testing.T) {
	e := newEnv(t)
	admin, _ := e.signIn("admin@example.com", authz.Admin)
	server := e.createServer(admin, "fra-1").Server.Id
	f := e.fixture(admin, server, "")
	e.deployable(admin, f, server, "")
	path := basePath + "/applications/" + f.application.String() + "/deployments"
	create := func() response {
		return e.do(request{method: "POST", path: path, cookie: admin, body: map[string]any{"type": "build"},
			headers: map[string]string{"Idempotency-Key": "one"}})
	}
	first := create()
	if first.Code != 202 {
		t.Fatalf("create: %d %s", first.Code, first.Body)
	}
	d := decode[apiv1.Deployment](t, first)
	if got := first.Header().Get("Location"); got != basePath+"/deployments/"+d.Id.String() {
		t.Errorf("Location = %q", got)
	}
	if again := create(); again.Code != 202 || decode[apiv1.Deployment](t, again).Id != d.Id {
		t.Errorf("repeat: %d %s", again.Code, again.Body)
	}
	logs := e.do(request{method: "GET", path: basePath + "/deployments/" + d.Id.String() + "/logs", cookie: admin})
	if page := decode[apiv1.DeploymentLogPage](t, logs); logs.Code != 200 || page.Complete {
		t.Errorf("logs: %d %s", logs.Code, logs.Body)
	}
}
