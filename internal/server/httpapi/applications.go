package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/applications"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// ListApplications implements apiv1.StrictServerInterface.
func (h *handlers) ListApplications(ctx context.Context, req apiv1.ListApplicationsRequestObject) (apiv1.ListApplicationsResponseObject, error) {
	limit, before, err := pageParams(req.Params.Limit, req.Params.Cursor)
	if err != nil {
		return nil, err
	}
	found, more, err := h.api.applications.List(ctx, principal(ctx), req.ProjectId, limit, before)
	if err != nil {
		return nil, err
	}
	list := apiv1.ApplicationList{Items: make([]apiv1.Application, len(found))}
	for i, a := range found {
		if list.Items[i], err = h.applicationDTO(ctx, a); err != nil {
			return nil, err
		}
	}
	if more && len(found) > 0 {
		next := encodeCursor(found[len(found)-1].ID)
		list.NextCursor = &next
	}
	return apiv1.ListApplications200JSONResponse(list), nil
}

// CreateApplication implements apiv1.StrictServerInterface.
func (h *handlers) CreateApplication(ctx context.Context, req apiv1.CreateApplicationRequestObject) (apiv1.CreateApplicationResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, errNoBody
	}
	in := applications.New{
		ServerID: b.ServerId, Name: b.Name, Slug: b.Slug, GitURL: b.GitUrl, GitBranch: b.GitBranch,
		ContextDir: b.ContextDir, DockerfilePath: b.DockerfilePath, ContainerPort: b.ContainerPort,
		HealthPath: b.HealthPath, HealthTimeout: b.HealthTimeoutSeconds, MemoryMB: b.MemoryMb, CPUMillis: b.CpuMillis,
	}
	if b.GitCredentialId != nil {
		in.GitCredentialID = *b.GitCredentialId
	}
	a, err := h.api.applications.Create(ctx, principal(ctx), req.ProjectId, in)
	if err != nil {
		return nil, err
	}
	dto, err := h.applicationDTO(ctx, a)
	if err != nil {
		return nil, err
	}
	return apiv1.CreateApplication201JSONResponse(dto), nil
}

// GetApplication implements apiv1.StrictServerInterface.
func (h *handlers) GetApplication(ctx context.Context, req apiv1.GetApplicationRequestObject) (apiv1.GetApplicationResponseObject, error) {
	a, err := h.api.applications.Get(ctx, principal(ctx), req.ApplicationId)
	if err != nil {
		return nil, err
	}
	dto, err := h.applicationDTO(ctx, a)
	if err != nil {
		return nil, err
	}
	return apiv1.GetApplication200JSONResponse(dto), nil
}

// UpdateApplication implements apiv1.StrictServerInterface.
func (h *handlers) UpdateApplication(ctx context.Context, req apiv1.UpdateApplicationRequestObject) (apiv1.UpdateApplicationResponseObject, error) {
	fields, ok := ctx.Value(patchKey{}).(map[string]any)
	b := req.Body
	if !ok || b == nil {
		return nil, errNoBody
	}
	patch := applications.Patch{
		Name: b.Name, GitURL: b.GitUrl, GitBranch: b.GitBranch, ContextDir: b.ContextDir,
		DockerfilePath: b.DockerfilePath, ContainerPort: b.ContainerPort, HealthTimeout: b.HealthTimeoutSeconds,
		MemoryMB: b.MemoryMb, CPUMillis: b.CpuMillis,
	}
	if _, set := fields["git_credential_id"]; set {
		id := uuid.Nil
		if b.GitCredentialId != nil {
			id = *b.GitCredentialId
		}
		patch.GitCredentialID = &id
	}
	if _, set := fields["health_path"]; set {
		patch.HealthPath = &b.HealthPath
	}
	a, err := h.api.applications.Update(ctx, principal(ctx), req.ApplicationId, patch)
	if err != nil {
		return nil, err
	}
	dto, err := h.applicationDTO(ctx, a)
	if err != nil {
		return nil, err
	}
	return apiv1.UpdateApplication200JSONResponse(dto), nil
}

// DeleteApplication implements apiv1.StrictServerInterface.
func (h *handlers) DeleteApplication(ctx context.Context, req apiv1.DeleteApplicationRequestObject) (apiv1.DeleteApplicationResponseObject, error) {
	volumes := req.Params.DeleteVolumes != nil && *req.Params.DeleteVolumes
	if err := h.api.applications.Delete(ctx, principal(ctx), req.ApplicationId, volumes); err != nil {
		return nil, err
	}
	return apiv1.DeleteApplication202Response{}, nil
}

// ListEnvVars implements apiv1.StrictServerInterface.
func (h *handlers) ListEnvVars(ctx context.Context, req apiv1.ListEnvVarsRequestObject) (apiv1.ListEnvVarsResponseObject, error) {
	list, err := h.api.applications.ListVariables(ctx, principal(ctx), req.ApplicationId)
	if err != nil {
		return nil, err
	}
	return apiv1.ListEnvVars200JSONResponse(variablesDTO(list)), nil
}

// UpdateEnvVars implements apiv1.StrictServerInterface.
func (h *handlers) UpdateEnvVars(ctx context.Context, req apiv1.UpdateEnvVarsRequestObject) (apiv1.UpdateEnvVarsResponseObject, error) {
	if req.Body == nil {
		return nil, errNoBody
	}
	var set []applications.SetVariable
	if req.Body.Set != nil {
		for _, v := range *req.Body.Set {
			set = append(set, applications.SetVariable{
				Key: v.Key, Value: secret.New(v.Value), IsSecret: v.IsSecret,
				AvailableAtBuild: v.AvailableAtBuild != nil && *v.AvailableAtBuild,
			})
		}
	}
	var unset []string
	if req.Body.Unset != nil {
		unset = *req.Body.Unset
	}
	list, err := h.api.applications.UpdateVariables(ctx, principal(ctx), req.ApplicationId, set, unset)
	if err != nil {
		return nil, err
	}
	return apiv1.UpdateEnvVars200JSONResponse(variablesDTO(list)), nil
}

// applicationDTO needs the active deployment from the deployments module.
func (h *handlers) applicationDTO(ctx context.Context, a applications.Application) (apiv1.Application, error) {
	dto := apiv1.Application{
		Id: a.ID, ProjectId: a.ProjectID, ServerId: a.ServerID, Name: a.Name, Slug: a.Slug,
		Status: apiv1.ApplicationStatus(a.Status()), PendingChanges: a.PendingChanges(),
		RolloutStrategy: apiv1.ApplicationRolloutStrategy(a.RolloutStrategy()), CreatedAt: a.CreatedAt.UTC(),
		GitUrl: a.GitURL, GitBranch: a.GitBranch, ContextDir: a.ContextDir, DockerfilePath: a.DockerfilePath,
		ContainerPort: a.ContainerPort, HealthPath: a.HealthPath, HealthTimeoutSeconds: a.HealthTimeoutSeconds,
		MemoryMb: a.MemoryMB, CpuMillis: a.CPUMillis,
	}
	if a.GitCredentialID != uuid.Nil {
		dto.GitCredentialId = &a.GitCredentialID
	}
	if a.ObservedAt != nil {
		at := a.ObservedAt.UTC()
		dto.ObservedAt = &at
	}
	if a.ActiveDeploymentID != uuid.Nil && h.api.activeDeployment != nil {
		d, err := h.api.activeDeployment(ctx, a.ActiveDeploymentID)
		if err != nil {
			return apiv1.Application{}, err
		}
		dto.ActiveDeployment = d
	}
	if h.api.deployments != nil {
		action, err := h.api.deployments.LastAction(ctx, a.ID)
		if err != nil {
			return apiv1.Application{}, err
		}
		dto.LastAction = actionDTO(action)
	}
	return dto, nil
}

func variablesDTO(list applications.VariableList) apiv1.EnvVarList {
	out := apiv1.EnvVarList{Items: make([]apiv1.EnvVar, len(list.Items)), PendingChanges: list.PendingChanges}
	for i, v := range list.Items {
		out.Items[i] = apiv1.EnvVar{Key: v.Key, Value: v.Value, IsSecret: v.IsSecret, AvailableAtBuild: v.AvailableAtBuild}
	}
	return out
}
