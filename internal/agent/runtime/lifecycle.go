package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
)

func (r *Runtime) active(app string) (string, error) {
	a, ok := r.o.State.App(app)
	if !ok || a.Active == nil {
		return "", fail(CodeStartFailed, errors.New("the application has no container on this server"))
	}
	return containerName(a.Active.DeploymentID), nil
}

// Start starts the active container.
func (r *Runtime) Start(ctx context.Context, app string) error {
	return r.run(ctx, app, r.o.Docker.Start)
}

// Restart restarts the active container with its existing configuration.
func (r *Runtime) Restart(ctx context.Context, app string) error {
	return r.run(ctx, app, func(ctx context.Context, name string) error {
		return r.o.Docker.Restart(ctx, name, r.o.Timings.StopGrace)
	})
}

func (r *Runtime) run(ctx context.Context, app string, action func(context.Context, string) error) error {
	name, err := r.active(app)
	if err != nil {
		return err
	}
	if err := r.guard(ctx); err != nil {
		return err
	}
	if err := action(ctx, name); err != nil {
		return fail(CodeStartFailed, err)
	}
	r.clearFailures(app)
	return r.o.State.Update(app, func(a *App) { a.Stopped = false })
}

// Stop stops the active container and keeps it, so routes answer 503.
func (r *Runtime) Stop(ctx context.Context, app string) error {
	name, err := r.active(app)
	if err != nil {
		return err
	}
	if err := r.o.Docker.Stop(ctx, name, r.o.Timings.StopGrace); err != nil {
		return fail(CodeStartFailed, err)
	}
	return r.o.State.Update(app, func(a *App) { a.Stopped = true })
}

func (r *Runtime) removeContainers(ctx context.Context, app string) error {
	containers, err := r.o.Docker.List(ctx, LabelApp, app)
	if err != nil {
		return err
	}
	for _, c := range containers {
		if !isApplication(c) {
			continue
		}
		if serr := r.o.Docker.Stop(ctx, c.Name, r.o.Timings.StopGrace); serr != nil && !errors.Is(serr, dockerx.ErrNotFound) {
			err = errors.Join(err, serr)
		}
		err = errors.Join(err, r.o.Docker.Remove(ctx, c.Name))
	}
	return err
}

// RemoveApplication removes containers and images. Volumes are kept unless
// their IDs are given.
func (r *Runtime) RemoveApplication(ctx context.Context, app string, volumeIDs []string) error {
	if !idPattern.MatchString(app) {
		return fmt.Errorf("invalid application ID %q", app)
	}
	for _, id := range volumeIDs {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("invalid volume ID %q", id)
		}
	}
	if err := r.removeContainers(ctx, app); err != nil {
		return err
	}
	if err := r.upstreams.Remove(app); err != nil {
		return err
	}
	var err error
	for _, id := range volumeIDs {
		err = errors.Join(err, r.o.Docker.RemoveVolume(ctx, volumeName(id)))
	}
	if err != nil {
		return err
	}
	if err := r.o.State.Update(app, func(a *App) { a.Images = nil }); err != nil {
		return err
	}
	if err := r.pruneImages(ctx, app); err != nil {
		r.o.Logger.Warn("remove images", "application_id", app, "error", err)
	}
	return r.o.State.Delete(app)
}

// RemoveVolume deletes one volume of a stopped application, which is not
// deployed afterwards. Its images are kept for a redeploy.
func (r *Runtime) RemoveVolume(ctx context.Context, app, volumeID string) error {
	if !idPattern.MatchString(app) || !idPattern.MatchString(volumeID) {
		return errors.New("invalid identifier")
	}
	if a, ok := r.o.State.App(app); ok && a.Active != nil && !a.Stopped {
		return errors.New("stop the application before deleting a volume")
	}
	if err := r.removeContainers(ctx, app); err != nil {
		return err
	}
	if err := r.upstreams.Remove(app); err != nil {
		return err
	}
	if err := r.o.State.Update(app, func(a *App) { a.Active, a.Pending, a.Stopped = nil, nil, false }); err != nil {
		return err
	}
	return r.o.Docker.RemoveVolume(ctx, volumeName(volumeID))
}

// Tail follows the active container's output until ctx ends.
func (r *Runtime) Tail(ctx context.Context, app string, lines int, stdout, stderr io.Writer) error {
	name, err := r.active(app)
	if err != nil {
		return err
	}
	return r.o.Docker.Logs(ctx, name, min(max(lines, 0), 10_000), true, stdout, stderr)
}
