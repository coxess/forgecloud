package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/deployments"
	"github.com/coxess/forgecloud/internal/server/logs"
)

var errNoDeployments = apperr.New(apperr.ServiceUnavailable, "Deployments are not available.")

func (h *handlers) deploymentService() (*deployments.Service, error) {
	if h.api.deployments == nil {
		return nil, errNoDeployments
	}
	return h.api.deployments, nil
}

// ListDeployments implements apiv1.StrictServerInterface.
func (h *handlers) ListDeployments(ctx context.Context, req apiv1.ListDeploymentsRequestObject) (apiv1.ListDeploymentsResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	limit := defaultLimit
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	before := uuid.Nil
	if req.Params.Cursor != nil {
		if before, err = decodeCursor(*req.Params.Cursor); err != nil {
			return nil, err
		}
	}
	views, more, err := s.List(ctx, principal(ctx), req.ApplicationId, limit, before)
	if err != nil {
		return nil, err
	}
	list := apiv1.DeploymentList{Items: make([]apiv1.Deployment, len(views))}
	for i, v := range views {
		list.Items[i] = deploymentDTO(v)
	}
	if more && len(views) > 0 {
		next := encodeCursor(views[len(views)-1].ID)
		list.NextCursor = &next
	}
	return apiv1.ListDeployments200JSONResponse(list), nil
}

// CreateDeployment implements apiv1.StrictServerInterface.
func (h *handlers) CreateDeployment(ctx context.Context, req apiv1.CreateDeploymentRequestObject) (apiv1.CreateDeploymentResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, apperr.New(apperr.MalformedRequest, "A request body is required.")
	}
	p := principal(ctx)
	if ok, wait := s.Allow(p.UserID); !ok {
		return nil, rateLimited{wait}
	}
	in := deployments.Request{Type: string(req.Body.Type), Source: req.Body.SourceDeploymentId}
	if req.Params.IdempotencyKey != nil {
		in.Key = *req.Params.IdempotencyKey
	}
	v, err := s.Create(ctx, p, req.ApplicationId, in)
	if err != nil {
		return nil, err
	}
	return createdDeployment{deploymentDTO(v)}, nil
}

// createdDeployment is the 202 answer with the Location of the deployment.
type createdDeployment struct{ body apiv1.Deployment }

func (c createdDeployment) VisitCreateDeploymentResponse(w http.ResponseWriter) error {
	w.Header().Set("Location", basePath+"/deployments/"+c.body.Id.String())
	writeJSON(w, http.StatusAccepted, c.body)
	return nil
}

func deploymentDTO(v deployments.View) apiv1.Deployment {
	d := apiv1.Deployment{
		Id: v.ID, ApplicationId: v.ApplicationID, Number: v.Number, Type: apiv1.DeploymentType(v.Type),
		Status: apiv1.DeploymentStatus(v.Status), GitBranch: v.GitBranch, SourceDeploymentId: v.SourceID,
		CanRollBackTo: v.CanRollBackTo, ServerOnline: v.ServerOnline,
		TriggeredBy: apiv1.DeploymentActor{Id: v.TriggeredBy, DisplayName: v.TriggeredByName},
		CreatedAt:   v.CreatedAt.UTC(), StartedAt: utc(v.StartedAt), FinishedAt: utc(v.FinishedAt),
	}
	if v.CommitSHA != "" {
		d.CommitSha = &v.CommitSHA
	}
	if v.ErrorCode != "" {
		d.Error = &apiv1.DeploymentError{Code: v.ErrorCode, Message: v.ErrorMessage}
		if v.ErrorPhase != "" {
			d.Error.Phase = &v.ErrorPhase
		}
	}
	return d
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// GetDeployment implements apiv1.StrictServerInterface.
func (h *handlers) GetDeployment(ctx context.Context, req apiv1.GetDeploymentRequestObject) (apiv1.GetDeploymentResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	v, err := s.Get(ctx, principal(ctx), req.DeploymentId)
	if err != nil {
		return nil, err
	}
	return apiv1.GetDeployment200JSONResponse(deploymentDTO(v)), nil
}

// CancelDeployment implements apiv1.StrictServerInterface.
func (h *handlers) CancelDeployment(ctx context.Context, req apiv1.CancelDeploymentRequestObject) (apiv1.CancelDeploymentResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	v, done, err := s.Cancel(ctx, principal(ctx), req.DeploymentId)
	if err != nil {
		return nil, err
	}
	if done {
		return apiv1.CancelDeployment200JSONResponse(deploymentDTO(v)), nil
	}
	return apiv1.CancelDeployment202JSONResponse(deploymentDTO(v)), nil
}

// GetDeploymentLogs implements apiv1.StrictServerInterface.
func (h *handlers) GetDeploymentLogs(ctx context.Context, req apiv1.GetDeploymentLogsRequestObject) (apiv1.GetDeploymentLogsResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	after, limit := int64(0), logs.MaxPage
	if req.Params.AfterSeq != nil {
		after = *req.Params.AfterSeq
	}
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	page, err := s.Logs(ctx, principal(ctx), req.DeploymentId, after, limit)
	if err != nil {
		return nil, err
	}
	out := apiv1.DeploymentLogPage{
		Items: make([]apiv1.DeploymentLogLine, len(page.Lines)), NextAfterSeq: page.NextAfter,
		Complete: page.Complete, Truncated: page.Truncated,
	}
	for i, l := range page.Lines {
		out.Items[i] = logLineDTO(l)
	}
	return apiv1.GetDeploymentLogs200JSONResponse(out), nil
}

func logLineDTO(l logs.Line) apiv1.DeploymentLogLine {
	return apiv1.DeploymentLogLine{
		Seq: l.Seq, Stream: apiv1.DeploymentLogLineStream(l.Stream), Phase: l.Phase,
		LoggedAt: l.LoggedAt.UTC(), Content: l.Content,
	}
}
