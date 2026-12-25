package httpapi

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/jobs"
	"github.com/coxess/forgecloud/internal/server/logs"
	"github.com/coxess/forgecloud/internal/server/ws"
)

// Live is what the WebSocket needs beside the services.
type Live struct {
	Hub    *logs.Hub
	Agents ws.Agents
}

// socketHandler serves the WebSocket with the same session cookie as the API.
func (a *api) socketHandler(live Live, origin string) http.Handler {
	return ws.New(ws.Options{
		Authenticate: func(r *http.Request) (authz.Principal, error) {
			session, err := a.identity.Authenticate(r.Context(), sessionToken(r))
			if err != nil {
				return authz.Principal{}, err
			}
			return session.Principal(), nil
		},
		Origin: origin, Source: socketSource{a}, Agents: live.Agents, Hub: live.Hub, Log: a.log,
	})
}

// socketSource answers subscriptions with the same data as the API.
type socketSource struct{ api *api }

func (s socketSource) Deployment(ctx context.Context, p authz.Principal, id uuid.UUID) (any, bool, error) {
	v, err := s.api.deployments.Get(ctx, p, id)
	if err != nil {
		return nil, false, err
	}
	over := v.Status == string(jobs.Succeeded) || v.Status == string(jobs.Failed) || v.Status == string(jobs.Cancelled)
	return deploymentDTO(v), over, nil
}

func (s socketSource) Logs(ctx context.Context, p authz.Principal, id uuid.UUID, after int64) ([]ws.LogLine, bool, error) {
	page, err := s.api.deployments.Logs(ctx, p, id, after, logs.MaxPage)
	if err != nil {
		return nil, false, err
	}
	lines := make([]ws.LogLine, len(page.Lines))
	for i, l := range page.Lines {
		lines[i] = ws.Line(l)
	}
	return lines, page.Complete, nil
}

type applicationStatus struct {
	ApplicationID uuid.UUID `json:"application_id"`
	Status        string    `json:"status"`
}

func (s socketSource) Application(ctx context.Context, p authz.Principal, id uuid.UUID) (any, uuid.UUID, error) {
	app, err := s.api.deployments.Application(ctx, p, authz.ProjectRead, id)
	if err != nil {
		return nil, uuid.Nil, err
	}
	status := app.ObservedStatus
	if status != "not_deployed" && !app.ServerOnline {
		status = "unknown"
	}
	return applicationStatus{ApplicationID: id, Status: status}, app.ServerID, nil
}

func (s socketSource) ApplicationLogs(ctx context.Context, p authz.Principal, id uuid.UUID) (uuid.UUID, error) {
	app, err := s.api.deployments.Application(ctx, p, authz.LogsRead, id)
	return app.ServerID, err
}

func (s socketSource) Server(ctx context.Context, p authz.Principal, id uuid.UUID) (any, error) {
	view, err := s.api.servers.Get(ctx, p, id)
	if err != nil {
		return nil, err
	}
	return serverDTO(view), nil
}
