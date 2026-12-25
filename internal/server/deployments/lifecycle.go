package deployments

// Start, stop, restart and volumes. See
// docs/02-architecture/deployment-engine.md.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/coxess/forgecloud/internal/server/apperr"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/authz"
	"github.com/coxess/forgecloud/internal/server/jobs"
)

var (
	errNotDeployed = apperr.New(apperr.NoActiveDeployment, "The application has no container. Deploy it first.")
	errNotStopped  = apperr.New(apperr.ResourceInUse, "Stop the application before deleting a volume.")
)

// Act queues a start, stop or restart of the active container.
func (s *Service) Act(ctx context.Context, p authz.Principal, applicationID uuid.UUID, action jobs.Type) error {
	app, err := s.Application(ctx, p, authz.Deploy, applicationID)
	if err != nil {
		return err
	}
	if action != jobs.Start && action != jobs.Stop && action != jobs.Restart {
		return fmt.Errorf("unknown action %q", action)
	}
	return s.queue(ctx, p, app, applicationID, action, nil, "application."+string(action), applicationID,
		func(locked jobs.App) error {
			if !locked.ActiveDeploymentID.Valid || locked.ObservedStatus == jobs.StatusNotDeployed {
				return errNotDeployed
			}
			return nil
		})
}

// queue creates a job without a deployment.
func (s *Service) queue(ctx context.Context, p authz.Principal, app jobs.App, applicationID uuid.UUID, kind jobs.Type,
	params []byte, action string, target uuid.UUID, check func(jobs.App) error,
) error {
	now := s.now()
	targetType := "application"
	if kind == jobs.RemoveVolume {
		targetType = "volume"
	}
	event := audit.New(ctx, now, action, targetType).ByUser(p.UserID).On(target)
	event.ProjectID = uuid.NullUUID{UUID: app.ProjectID, Valid: true}
	err := s.store.Create(ctx, &jobs.Creation{
		Job: jobs.Job{
			ID: uuid.Must(uuid.NewV7()), ServerID: app.ServerID, ApplicationID: applicationID, Type: kind,
			Status: jobs.Pending, Params: params, NotAfter: now.Add(jobs.LightDeadline),
			RequestedBy: uuid.NullUUID{UUID: p.UserID, Valid: true}, CreatedAt: now,
		},
		Check: check, Events: []audit.Event{event},
	})
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		return errNotFound
	case errors.Is(err, jobs.ErrBusy):
		return errBusy
	case err != nil:
		var refused *apperr.Error
		if errors.As(err, &refused) {
			return err
		}
		return fmt.Errorf("queue %s: %w", kind, err)
	}
	s.audit.Committed(ctx, event)
	s.agents.Wake(app.ServerID)
	return nil
}

// LastAction returns the latest lifecycle job of an application, or nil. The
// caller has authorized already.
func (s *Service) LastAction(ctx context.Context, applicationID uuid.UUID) (*jobs.Job, error) {
	job, err := s.store.LastAction(ctx, applicationID)
	if errors.Is(err, jobs.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read last action: %w", err)
	}
	return &job, nil
}

// Volumes lists the volumes of an application.
func (s *Service) Volumes(ctx context.Context, p authz.Principal, applicationID uuid.UUID) ([]jobs.Volume, error) {
	if _, err := s.Application(ctx, p, authz.ProjectRead, applicationID); err != nil {
		return nil, err
	}
	volumes, err := s.store.Volumes(ctx, applicationID)
	if err != nil {
		return nil, fmt.Errorf("list volumes: %w", err)
	}
	return volumes, nil
}

var volumeName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)

// reserved are the directories a volume must not hide.
var reserved = []string{"proc", "sys", "dev", "etc"}

func validMountPath(p string) bool {
	if len(p) > 255 || p == "/" || !strings.HasPrefix(p, "/") || path.Clean(p) != p ||
		strings.ContainsFunc(p, func(r rune) bool { return unicode.IsControl(r) || r == ':' || r == '\\' }) {
		return false
	}
	first, _, _ := strings.Cut(p[1:], "/")
	return !slices.Contains(reserved, first)
}

// CreateVolume adds a volume. It is mounted from the next deployment on.
func (s *Service) CreateVolume(ctx context.Context, p authz.Principal, applicationID uuid.UUID, name, mountPath string) (jobs.Volume, error) {
	app, err := s.Application(ctx, p, authz.ResourceWrite, applicationID)
	if err != nil {
		return jobs.Volume{}, err
	}
	var invalid []apperr.FieldError
	if !volumeName.MatchString(name) {
		invalid = append(invalid, apperr.FieldError{Field: "name", Code: "invalid", Message: "Use lower case letters, digits and inner hyphens."})
	}
	if !validMountPath(mountPath) {
		invalid = append(invalid, apperr.FieldError{Field: "mount_path", Code: "invalid",
			Message: "Use an absolute path such as /data, outside /proc, /sys, /dev and /etc."})
	}
	if len(invalid) > 0 {
		return jobs.Volume{}, apperr.Invalid(invalid...)
	}
	now := s.now()
	v := jobs.Volume{ID: uuid.Must(uuid.NewV7()), ApplicationID: applicationID, Name: name, MountPath: mountPath, CreatedAt: now}
	event := audit.New(ctx, now, "volume.create", "volume").ByUser(p.UserID).On(v.ID).With("mount_path", mountPath)
	event.ProjectID = uuid.NullUUID{UUID: app.ProjectID, Valid: true}
	switch err := s.store.CreateVolume(ctx, v, event); {
	case errors.Is(err, jobs.ErrNotFound):
		return jobs.Volume{}, errNotFound
	case errors.Is(err, jobs.ErrVolumeExists):
		return jobs.Volume{}, apperr.New(apperr.AlreadyExists, "A volume with this name or mount path already exists.")
	case err != nil:
		return jobs.Volume{}, fmt.Errorf("create volume: %w", err)
	}
	s.audit.Committed(ctx, event)
	return v, nil
}

// DeleteVolume queues the removal of a volume and its data.
func (s *Service) DeleteVolume(ctx context.Context, p authz.Principal, id uuid.UUID) (jobs.Volume, error) {
	v, err := s.store.Volume(ctx, id)
	if errors.Is(err, jobs.ErrNotFound) {
		return jobs.Volume{}, errNotFound
	}
	if err != nil {
		return jobs.Volume{}, fmt.Errorf("read volume: %w", err)
	}
	app, err := s.Application(ctx, p, authz.ResourceDelete, v.ApplicationID)
	if err != nil {
		return jobs.Volume{}, err
	}
	params, err := json.Marshal(jobs.VolumeParams{VolumeID: id})
	if err != nil {
		return jobs.Volume{}, err
	}
	err = s.queue(ctx, p, app, v.ApplicationID, jobs.RemoveVolume, params, "volume.delete", id, func(locked jobs.App) error {
		if locked.ObservedStatus != jobs.StatusStopped && locked.ObservedStatus != jobs.StatusNotDeployed {
			return errNotStopped
		}
		return nil
	})
	if err != nil {
		return jobs.Volume{}, err
	}
	v.Deleting = true
	return v, nil
}
