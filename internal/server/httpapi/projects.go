package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/projects"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// pageParams reads the limit and cursor of a list.
func pageParams(limit *int, after *string) (int, uuid.UUID, error) {
	n := defaultLimit
	if limit != nil {
		n = *limit
	}
	if after == nil {
		return n, uuid.Nil, nil
	}
	before, err := decodeCursor(*after)
	return n, before, err
}

var errNoBody = apperr.New(apperr.MalformedRequest, "A request body is required.")

// ListProjects implements apiv1.StrictServerInterface.
func (h *handlers) ListProjects(ctx context.Context, req apiv1.ListProjectsRequestObject) (apiv1.ListProjectsResponseObject, error) {
	limit, before, err := pageParams(req.Params.Limit, req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	found, more, err := h.api.projects.List(ctx, principal(ctx), limit, before)
	if err != nil {
		return nil, err
	}
	list := apiv1.ProjectList{Items: make([]apiv1.Project, len(found))}
	for i, p := range found {
		list.Items[i] = projectDTO(p)
	}
	if more && len(found) > 0 {
		next := encodeCursor(found[len(found)-1].ID)
		list.NextCursor = &next
	}
	return apiv1.ListProjects200JSONResponse(list), nil
}

// CreateProject implements apiv1.StrictServerInterface.
func (h *handlers) CreateProject(ctx context.Context, req apiv1.CreateProjectRequestObject) (apiv1.CreateProjectResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody
	}
	p, err := h.api.projects.Create(ctx, principal(ctx), req.Body.Name, req.Body.Slug)
	if err != nil {
		return nil, err
	}
	return apiv1.CreateProject201JSONResponse(projectDTO(p)), nil
}

// GetProject implements apiv1.StrictServerInterface.
func (h *handlers) GetProject(ctx context.Context, req apiv1.GetProjectRequestObject) (apiv1.GetProjectResponseObject, error) {
	p, err := h.api.projects.Get(ctx, principal(ctx), req.ProjectId)
	if err != nil {
		return nil, err
	}
	choices, err := h.api.projects.CredentialChoices(ctx, p)
	if err != nil {
		return nil, err
	}
	dto := projectDTO(p)
	if choices != nil {
		summaries := make([]apiv1.GitCredentialSummary, len(choices))
		for i, c := range choices {
			summaries[i] = apiv1.GitCredentialSummary{Id: c.ID, Name: c.Name, Host: c.Host}
		}
		dto.GitCredentials = &summaries
	}
	return apiv1.GetProject200JSONResponse(dto), nil
}

// ListProjectServers implements apiv1.StrictServerInterface.
func (h *handlers) ListProjectServers(ctx context.Context, req apiv1.ListProjectServersRequestObject) (apiv1.ListProjectServersResponseObject, error) {
	found, err := h.api.projects.Servers(ctx, principal(ctx), req.ProjectId)
	if err != nil {
		return nil, err
	}
	list := apiv1.ProjectServerList{Items: make([]apiv1.ProjectServer, len(found))}
	for i, s := range found {
		list.Items[i] = apiv1.ProjectServer{
			Id: s.ID, Name: s.Name, Status: apiv1.ServerStatus(s.Status),
			PublicIpv4: address(s.PublicIPv4), PublicIpv6: address(s.PublicIPv6),
		}
	}
	return apiv1.ListProjectServers200JSONResponse(list), nil
}

// GrantProjectServer implements apiv1.StrictServerInterface.
func (h *handlers) GrantProjectServer(ctx context.Context, req apiv1.GrantProjectServerRequestObject) (apiv1.GrantProjectServerResponseObject, error) {
	if err := h.api.projects.Grant(ctx, principal(ctx), req.ProjectId, req.ServerId); err != nil {
		return nil, err
	}
	return apiv1.GrantProjectServer204Response{}, nil
}

// WithdrawProjectServer implements apiv1.StrictServerInterface.
func (h *handlers) WithdrawProjectServer(ctx context.Context, req apiv1.WithdrawProjectServerRequestObject) (apiv1.WithdrawProjectServerResponseObject, error) {
	if err := h.api.projects.Withdraw(ctx, principal(ctx), req.ProjectId, req.ServerId); err != nil {
		return nil, err
	}
	return apiv1.WithdrawProjectServer204Response{}, nil
}

// ListGitCredentials implements apiv1.StrictServerInterface.
func (h *handlers) ListGitCredentials(ctx context.Context, req apiv1.ListGitCredentialsRequestObject) (apiv1.ListGitCredentialsResponseObject, error) {
	found, err := h.api.projects.Credentials(ctx, principal(ctx), req.ProjectId)
	if err != nil {
		return nil, err
	}
	list := apiv1.GitCredentialList{Items: make([]apiv1.GitCredential, len(found))}
	for i, c := range found {
		list.Items[i] = credentialDTO(c)
	}
	return apiv1.ListGitCredentials200JSONResponse(list), nil
}

// CreateGitCredential implements apiv1.StrictServerInterface.
func (h *handlers) CreateGitCredential(ctx context.Context, req apiv1.CreateGitCredentialRequestObject) (apiv1.CreateGitCredentialResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody
	}
	c, err := h.api.projects.CreateCredential(ctx, principal(ctx), req.ProjectId, projects.NewCredential{
		Name: req.Body.Name, Host: req.Body.Host, Username: req.Body.Username, Token: secret.New(req.Body.Token),
	})
	if err != nil {
		return nil, err
	}
	return apiv1.CreateGitCredential201JSONResponse(credentialDTO(c)), nil
}

// DeleteGitCredential implements apiv1.StrictServerInterface.
func (h *handlers) DeleteGitCredential(ctx context.Context, req apiv1.DeleteGitCredentialRequestObject) (apiv1.DeleteGitCredentialResponseObject, error) {
	if err := h.api.projects.DeleteCredential(ctx, principal(ctx), req.ProjectId, req.CredentialId); err != nil {
		return nil, err
	}
	return apiv1.DeleteGitCredential204Response{}, nil
}

func projectDTO(p projects.Project) apiv1.Project {
	return apiv1.Project{Id: p.ID, Name: p.Name, Slug: p.Slug, Role: apiv1.ProjectRole(p.Role), CreatedAt: p.CreatedAt.UTC()}
}

func credentialDTO(c projects.Credential) apiv1.GitCredential {
	return apiv1.GitCredential{Id: c.ID, Name: c.Name, Host: c.Host, Username: c.Username, CreatedAt: c.CreatedAt.UTC()}
}
