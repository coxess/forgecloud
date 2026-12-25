package httpapi

import (
	"context"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
)

// StartApplication implements apiv1.StrictServerInterface.
func (h *handlers) StartApplication(context.Context, apiv1.StartApplicationRequestObject) (apiv1.StartApplicationResponseObject, error) {
	return nil, errNoDeployments
}

// StopApplication implements apiv1.StrictServerInterface.
func (h *handlers) StopApplication(context.Context, apiv1.StopApplicationRequestObject) (apiv1.StopApplicationResponseObject, error) {
	return nil, errNoDeployments
}

// RestartApplication implements apiv1.StrictServerInterface.
func (h *handlers) RestartApplication(context.Context, apiv1.RestartApplicationRequestObject) (apiv1.RestartApplicationResponseObject, error) {
	return nil, errNoDeployments
}

// ListVolumes implements apiv1.StrictServerInterface.
func (h *handlers) ListVolumes(context.Context, apiv1.ListVolumesRequestObject) (apiv1.ListVolumesResponseObject, error) {
	return nil, errNoDeployments
}

// CreateVolume implements apiv1.StrictServerInterface.
func (h *handlers) CreateVolume(context.Context, apiv1.CreateVolumeRequestObject) (apiv1.CreateVolumeResponseObject, error) {
	return nil, errNoDeployments
}

// DeleteVolume implements apiv1.StrictServerInterface.
func (h *handlers) DeleteVolume(context.Context, apiv1.DeleteVolumeRequestObject) (apiv1.DeleteVolumeResponseObject, error) {
	return nil, errNoDeployments
}
