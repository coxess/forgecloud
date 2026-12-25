package httpapi

// Phase 2 operations not implemented yet. Remove each stub as it is written.

import (
	"context"
	"errors"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
)

var errNotImplemented = errors.New("not implemented")

func (h *handlers) DeleteApplication(context.Context, apiv1.DeleteApplicationRequestObject) (apiv1.DeleteApplicationResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetApplication(context.Context, apiv1.GetApplicationRequestObject) (apiv1.GetApplicationResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) UpdateApplication(context.Context, apiv1.UpdateApplicationRequestObject) (apiv1.UpdateApplicationResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListDeployments(context.Context, apiv1.ListDeploymentsRequestObject) (apiv1.ListDeploymentsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CreateDeployment(context.Context, apiv1.CreateDeploymentRequestObject) (apiv1.CreateDeploymentResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListDomains(context.Context, apiv1.ListDomainsRequestObject) (apiv1.ListDomainsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CreateDomain(context.Context, apiv1.CreateDomainRequestObject) (apiv1.CreateDomainResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListEnvVars(context.Context, apiv1.ListEnvVarsRequestObject) (apiv1.ListEnvVarsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) UpdateEnvVars(context.Context, apiv1.UpdateEnvVarsRequestObject) (apiv1.UpdateEnvVarsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetDeployment(context.Context, apiv1.GetDeploymentRequestObject) (apiv1.GetDeploymentResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CancelDeployment(context.Context, apiv1.CancelDeploymentRequestObject) (apiv1.CancelDeploymentResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetDeploymentLogs(context.Context, apiv1.GetDeploymentLogsRequestObject) (apiv1.GetDeploymentLogsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) DeleteDomain(context.Context, apiv1.DeleteDomainRequestObject) (apiv1.DeleteDomainResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CheckDomain(context.Context, apiv1.CheckDomainRequestObject) (apiv1.CheckDomainResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListProjects(context.Context, apiv1.ListProjectsRequestObject) (apiv1.ListProjectsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CreateProject(context.Context, apiv1.CreateProjectRequestObject) (apiv1.CreateProjectResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GetProject(context.Context, apiv1.GetProjectRequestObject) (apiv1.GetProjectResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListApplications(context.Context, apiv1.ListApplicationsRequestObject) (apiv1.ListApplicationsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CreateApplication(context.Context, apiv1.CreateApplicationRequestObject) (apiv1.CreateApplicationResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListGitCredentials(context.Context, apiv1.ListGitCredentialsRequestObject) (apiv1.ListGitCredentialsResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) CreateGitCredential(context.Context, apiv1.CreateGitCredentialRequestObject) (apiv1.CreateGitCredentialResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) DeleteGitCredential(context.Context, apiv1.DeleteGitCredentialRequestObject) (apiv1.DeleteGitCredentialResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) ListProjectServers(context.Context, apiv1.ListProjectServersRequestObject) (apiv1.ListProjectServersResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) WithdrawProjectServer(context.Context, apiv1.WithdrawProjectServerRequestObject) (apiv1.WithdrawProjectServerResponseObject, error) {
	return nil, errNotImplemented
}

func (h *handlers) GrantProjectServer(context.Context, apiv1.GrantProjectServerRequestObject) (apiv1.GrantProjectServerResponseObject, error) {
	return nil, errNotImplemented
}
