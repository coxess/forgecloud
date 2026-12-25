package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Reporter receives the progress of one deployment.
type Reporter interface {
	// Phase records a phase before the work of it begins. An error stops the
	// deployment. Entering routing is the last chance to cancel.
	Phase(phase agentv1.DeploymentPhase) error
	// System adds a line to the deployment log.
	System(message string)
	// Output receives container output for the deployment log.
	Output(stream agentv1.LogStream) io.Writer
}

// Deploy rolls out an image that exists on this server. Until the upstream file
// is replaced, a failure leaves the old version serving. Problems after that
// are returned as warnings.
func (r *Runtime) Deploy(ctx context.Context, spec *agentv1.DeploySpec, image string, report Reporter) (warnings []string, err error) {
	if err := r.Check(spec); err != nil {
		return nil, fail(CodePolicy, err)
	}
	app, project := spec.GetApplicationId(), spec.GetProjectId()
	name := containerName(spec.GetDeploymentId())
	release := &Release{
		DeploymentID: spec.GetDeploymentId(), ProjectID: project, ImageID: image,
		Port: spec.GetRuntime().GetContainerPort(), HealthPath: spec.GetRuntime().GetHealthPath(),
		HasVolumes: len(spec.GetRuntime().GetVolumes()) > 0,
	}
	if ok, err := r.o.Docker.ImageExists(ctx, image); err != nil {
		return nil, fail(CodeStartFailed, err)
	} else if !ok {
		return nil, fail(CodeImageNotAvailable, fmt.Errorf("image %s is not on this server", image))
	}
	old, _ := r.o.State.App(app)
	if old.Active != nil && old.Active.DeploymentID == release.DeploymentID {
		return nil, fail(CodeStartFailed, errors.New("this deployment is already active"))
	}

	if err := report.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING); err != nil {
		return nil, err
	}
	if err := r.guard(ctx); err != nil {
		return nil, err
	}
	if err := r.ensureProject(ctx, project); err != nil {
		return nil, fail(CodeStartFailed, err)
	}
	for _, v := range spec.GetRuntime().GetVolumes() {
		labels := map[string]string{LabelManaged: "true", LabelApp: app, LabelProject: project}
		if err := r.o.Docker.CreateVolume(ctx, volumeName(v.GetVolumeId()), labels); err != nil {
			return nil, fail(CodeStartFailed, err)
		}
	}

	// With volumes, two processes must never write at once: stop first.
	stopFirst := old.Active != nil && !old.Stopped && (release.HasVolumes || old.Active.HasVolumes)
	stopped, committed := false, false
	defer func() {
		if err == nil || committed {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		removed := r.o.Docker.Remove(cleanup, name)
		if removed != nil {
			report.System("could not remove the new container: " + removed.Error())
		}
		// Never two writers: the old one returns only once the new one is gone.
		if stopped && removed == nil {
			report.System("starting the previous version again")
			if serr := r.o.Docker.Start(cleanup, containerName(old.Active.DeploymentID)); serr != nil {
				report.System("could not start the previous version: " + serr.Error())
			}
		}
		if serr := r.o.State.Update(app, func(a *App) { a.Pending = nil }); serr != nil {
			r.o.Logger.Error("write state", "error", serr)
		}
	}()

	if err := r.o.State.Update(app, func(a *App) { a.Pending = release }); err != nil {
		return nil, fail(CodeStartFailed, err)
	}
	// Leftovers of an earlier failure, which could still write to a volume.
	keep := []string{}
	if old.Active != nil {
		keep = append(keep, containerName(old.Active.DeploymentID))
	}
	if err := r.removeOthers(ctx, app, 0, keep...); err != nil {
		return nil, fail(CodeStartFailed, err)
	}
	if err := r.o.Docker.Create(ctx, r.containerSpec(spec, image)); err != nil {
		return nil, fail(CodeStartFailed, err)
	}
	if stopFirst {
		report.System("stopping the previous version, which shares volumes")
		stopped = true // a failed stop may still have stopped it
		if err := r.o.Docker.Stop(ctx, containerName(old.Active.DeploymentID), r.o.Timings.StopGrace); err != nil && !errors.Is(err, dockerx.ErrNotFound) {
			return nil, fail(CodeStartFailed, err)
		}
	}
	if err := r.o.Docker.Start(ctx, name); err != nil {
		return nil, fail(CodeStartFailed, err)
	}

	if err := report.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_VERIFYING); err != nil {
		return nil, err
	}
	window := r.o.Timings.HealthWindow
	if s := spec.GetRuntime().GetHealthTimeoutSeconds(); s > 0 {
		window = time.Duration(s) * time.Second
	}
	if err := r.waitHealthy(ctx, name, release, window, report); err != nil {
		return nil, err
	}

	if err := report.Phase(agentv1.DeploymentPhase_DEPLOYMENT_PHASE_ROUTING); err != nil {
		return nil, err
	}
	// Cancellation is refused from here on.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
	defer cancel()
	ingress := ingressNetwork(project)
	if err := r.o.Docker.Connect(ctx, ingress, name, nil); err != nil {
		return nil, fail(CodeRouteFailed, err)
	}
	got, err := r.o.Docker.Inspect(ctx, name)
	if err != nil {
		return nil, fail(CodeRouteFailed, err)
	}
	if got.State != "running" || !got.IPs[ingress].IsValid() {
		return nil, fail(CodeRouteFailed, fmt.Errorf("%s is not reachable on the ingress network", name))
	}
	if err := r.upstreams.Set(app, name, release.Port); err != nil {
		// The rename may have happened even though a later step failed.
		if current, _ := r.upstreams.Container(app); current != name {
			return nil, fail(CodeRouteFailed, err)
		}
		warnings = append(warnings, "upstream file: "+err.Error())
	}
	committed = true
	report.System("traffic switched to the new version")
	return append(warnings, r.finishSwitch(ctx, app, release, true)...), nil
}

// finishSwitch records the new release and removes every other container of
// the application. Its problems are warnings.
func (r *Runtime) finishSwitch(ctx context.Context, app string, release *Release, drain bool) (warnings []string) {
	err := r.o.State.Update(app, func(a *App) {
		a.Active, a.Pending, a.Stopped = release, nil, false
		others := slices.DeleteFunc(slices.Clone(a.Images), func(id string) bool { return id == release.ImageID })
		// The active image and the 5 most recent successful ones besides it.
		a.Images = append([]string{release.ImageID}, others[:min(len(others), keepImages)]...)
	})
	if err != nil {
		warnings = append(warnings, "write state: "+err.Error())
	}
	r.clearFailures(app)
	var wait time.Duration
	if drain {
		wait = r.o.Timings.Drain
	}
	if err := r.removeOthers(ctx, app, wait, containerName(release.DeploymentID)); err != nil {
		warnings = append(warnings, "remove the old container: "+err.Error())
	}
	if err := r.pruneImages(ctx, app); err != nil {
		warnings = append(warnings, "remove old images: "+err.Error())
	}
	return warnings
}

// removeOthers stops and removes the application's containers that are not
// named in keep, after waiting drain if there is any.
func (r *Runtime) removeOthers(ctx context.Context, app string, drain time.Duration, keep ...string) error {
	containers, err := r.o.Docker.List(ctx, LabelApp, app)
	if err != nil {
		return err
	}
	containers = slices.DeleteFunc(containers, func(c dockerx.Container) bool {
		return slices.Contains(keep, c.Name) || !isApplication(c)
	})
	if drain > 0 && len(containers) > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(drain):
		}
	}
	for _, c := range containers {
		if serr := r.o.Docker.Stop(ctx, c.Name, r.o.Timings.StopGrace); serr != nil && !errors.Is(serr, dockerx.ErrNotFound) {
			err = errors.Join(err, serr)
		}
		err = errors.Join(err, r.o.Docker.Remove(ctx, c.Name))
	}
	return err
}

// isApplication excludes build containers, which belong to the builder.
func isApplication(c dockerx.Container) bool {
	return c.Labels[LabelManaged] == "true" && c.Labels["forgecloud.role"] != "build"
}

func (r *Runtime) pruneImages(ctx context.Context, app string) error {
	state, _ := r.o.State.App(app)
	images, err := r.o.Docker.Images(ctx, LabelManaged, "true")
	if err != nil {
		return err
	}
	prefix := "forgecloud/" + app + ":"
	for _, img := range images {
		ours := slices.ContainsFunc(img.Tags, func(t string) bool { return strings.HasPrefix(t, prefix) })
		if ours && !slices.Contains(state.Images, img.ID) {
			err = errors.Join(err, r.o.Docker.RemoveImage(ctx, img.ID))
		}
	}
	return err
}

// Recover cleans up after a deployment that was running when the agent stopped.
// It reports whether the switch had already happened. The upstream file is
// authoritative. After an error it can be called again.
func (r *Runtime) Recover(ctx context.Context, app, deployment string) (switched bool, warnings []string, err error) {
	name := containerName(deployment)
	current, err := r.upstreams.Container(app)
	if err != nil {
		return false, nil, err
	}
	// Nothing below works without Docker, and a half-done cleanup would be
	// reported as final.
	if _, err := r.o.Docker.List(ctx, LabelApp, app); err != nil {
		return current == name, nil, err
	}
	state, _ := r.o.State.App(app)
	if current == name {
		release := state.Pending
		if release == nil || release.DeploymentID != deployment {
			// state.json was written, the old container may still be there.
			release = state.Active
		}
		if release == nil || release.DeploymentID != deployment {
			return true, nil, nil
		}
		return true, r.finishSwitch(ctx, app, release, false), nil
	}
	if err := r.o.Docker.Remove(ctx, name); err != nil {
		return false, nil, err
	}
	if state.Active != nil && !state.Stopped && state.Active.DeploymentID != deployment {
		if err := r.guard(ctx); err != nil {
			return false, nil, err
		}
		if err := r.o.Docker.Start(ctx, containerName(state.Active.DeploymentID)); err != nil && !errors.Is(err, dockerx.ErrNotFound) {
			return false, nil, err
		}
	}
	return false, nil, r.o.State.Update(app, func(a *App) { a.Pending = nil })
}
