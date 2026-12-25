package httpapi

import (
	"context"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/jobs"
)

// act queues a lifecycle action and returns the application with it.
func (h *handlers) act(ctx context.Context, id uuid.UUID, action jobs.Type) (apiv1.Application, error) {
	s, err := h.deploymentService()
	if err != nil {
		return apiv1.Application{}, err
	}
	p := principal(ctx)
	if err := s.Act(ctx, p, id, action); err != nil {
		return apiv1.Application{}, err
	}
	a, err := h.api.applications.Get(ctx, p, id)
	if err != nil {
		return apiv1.Application{}, err
	}
	return h.applicationDTO(ctx, a)
}

// StartApplication implements apiv1.StrictServerInterface.
func (h *handlers) StartApplication(ctx context.Context, req apiv1.StartApplicationRequestObject) (apiv1.StartApplicationResponseObject, error) {
	a, err := h.act(ctx, req.ApplicationId, jobs.Start)
	if err != nil {
		return nil, err
	}
	return apiv1.StartApplication202JSONResponse(a), nil
}

// StopApplication implements apiv1.StrictServerInterface.
func (h *handlers) StopApplication(ctx context.Context, req apiv1.StopApplicationRequestObject) (apiv1.StopApplicationResponseObject, error) {
	a, err := h.act(ctx, req.ApplicationId, jobs.Stop)
	if err != nil {
		return nil, err
	}
	return apiv1.StopApplication202JSONResponse(a), nil
}

// RestartApplication implements apiv1.StrictServerInterface.
func (h *handlers) RestartApplication(ctx context.Context, req apiv1.RestartApplicationRequestObject) (apiv1.RestartApplicationResponseObject, error) {
	a, err := h.act(ctx, req.ApplicationId, jobs.Restart)
	if err != nil {
		return nil, err
	}
	return apiv1.RestartApplication202JSONResponse(a), nil
}

func actionDTO(j *jobs.Job) *apiv1.ApplicationAction {
	if j == nil {
		return nil
	}
	a := &apiv1.ApplicationAction{
		Type: apiv1.ApplicationActionType(j.Type), Status: apiv1.ApplicationActionStatus(j.Status),
		CreatedAt: j.CreatedAt.UTC(), FinishedAt: utc(j.FinishedAt),
	}
	if j.ErrorCode != "" {
		a.Error = &apiv1.ActionError{Code: j.ErrorCode, Message: j.ErrorMessage}
	}
	return a
}

func volumeDTO(v jobs.Volume) apiv1.Volume {
	return apiv1.Volume{
		Id: v.ID, ApplicationId: v.ApplicationID, Name: v.Name, MountPath: v.MountPath,
		Deleting: v.Deleting, CreatedAt: v.CreatedAt.UTC(),
	}
}

// ListVolumes implements apiv1.StrictServerInterface.
func (h *handlers) ListVolumes(ctx context.Context, req apiv1.ListVolumesRequestObject) (apiv1.ListVolumesResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	volumes, err := s.Volumes(ctx, principal(ctx), req.ApplicationId)
	if err != nil {
		return nil, err
	}
	out := apiv1.VolumeList{Items: make([]apiv1.Volume, len(volumes))}
	for i, v := range volumes {
		out.Items[i] = volumeDTO(v)
	}
	return apiv1.ListVolumes200JSONResponse(out), nil
}

// CreateVolume implements apiv1.StrictServerInterface.
func (h *handlers) CreateVolume(ctx context.Context, req apiv1.CreateVolumeRequestObject) (apiv1.CreateVolumeResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, errNoBody
	}
	v, err := s.CreateVolume(ctx, principal(ctx), req.ApplicationId, req.Body.Name, req.Body.MountPath)
	if err != nil {
		return nil, err
	}
	return apiv1.CreateVolume201JSONResponse(volumeDTO(v)), nil
}

// DeleteVolume implements apiv1.StrictServerInterface.
func (h *handlers) DeleteVolume(ctx context.Context, req apiv1.DeleteVolumeRequestObject) (apiv1.DeleteVolumeResponseObject, error) {
	s, err := h.deploymentService()
	if err != nil {
		return nil, err
	}
	v, err := s.DeleteVolume(ctx, principal(ctx), req.VolumeId)
	if err != nil {
		return nil, err
	}
	return apiv1.DeleteVolume202JSONResponse(volumeDTO(v)), nil
}
