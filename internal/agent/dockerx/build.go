// Docker operations of the build engine and of its network rules.

package dockerx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// BuildRoleLabel marks the disposable containers of a build, which are not
// applications.
const (
	BuildRoleLabel = "forgecloud.role"
	BuildRole      = "build"
)

// BuildMount is a bind mount of a host path, or a named volume.
type BuildMount struct {
	Source, Target string
	ReadOnly       bool
	Volume         bool
}

// BuildContainer describes one disposable container.
type BuildContainer struct {
	Name, Image, User, Network string
	Entrypoint, Cmd, Env       []string
	Mounts                     []BuildMount
	MemoryBytes, NanoCPUs      int64
	PidsLimit                  int64

	// Confined drops every capability and mounts the root read-only, with a
	// tmpfs on /tmp.
	Confined bool
	// Rootless relaxes what rootless BuildKit needs: seccomp, AppArmor and the
	// masked system paths. It is never privileged.
	Rootless bool
	// AppArmorProfile replaces "unconfined" for a rootless container.
	AppArmorProfile string
}

// BuildExit is how a build container ended.
type BuildExit struct {
	Code      int
	OOMKilled bool
}

func (s BuildContainer) createOptions() client.ContainerCreateOptions {
	pids := s.PidsLimit
	host := &container.HostConfig{
		NetworkMode: container.NetworkMode(s.Network),
		Resources: container.Resources{
			Memory:     s.MemoryBytes,
			MemorySwap: s.MemoryBytes,
			NanoCPUs:   s.NanoCPUs,
			PidsLimit:  &pids,
		},
		Sysctls:   map[string]string{"net.ipv6.conf.all.disable_ipv6": "1"},
		LogConfig: container.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
	}
	for _, m := range s.Mounts {
		kind := mount.TypeBind
		if m.Volume {
			kind = mount.TypeVolume
		}
		host.Mounts = append(host.Mounts, mount.Mount{Type: kind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	if s.Confined {
		host.CapDrop = []string{"ALL"}
		host.SecurityOpt = []string{"no-new-privileges"}
		host.ReadonlyRootfs = true
		host.Tmpfs = map[string]string{"/tmp": "rw,nosuid,nodev,size=64m"}
	}
	if s.Rootless {
		profile := s.AppArmorProfile
		if profile == "" {
			profile = "unconfined"
		}
		host.SecurityOpt = []string{"seccomp=unconfined", "apparmor=" + profile}
		// Empty, not nil: nil keeps the defaults of the daemon.
		host.MaskedPaths = []string{}
		host.ReadonlyPaths = []string{}
	}
	return client.ContainerCreateOptions{
		Name: s.Name,
		Config: &container.Config{
			Image:      s.Image,
			User:       s.User,
			Entrypoint: s.Entrypoint,
			Cmd:        s.Cmd,
			Env:        s.Env,
			Labels:     map[string]string{"forgecloud.managed": "true", BuildRoleLabel: BuildRole},
		},
		HostConfig: host,
	}
}

// BuildRun runs a container to its end, copies its output to out and removes
// it. When ctx ends, the container is killed and ctx.Err() returned.
func (c *Client) BuildRun(ctx context.Context, spec BuildContainer, out io.Writer) (BuildExit, error) {
	created, err := c.api.ContainerCreate(ctx, spec.createOptions())
	if err != nil {
		return BuildExit{}, fmt.Errorf("create build container: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		// A container that stays is removed by BuildRemoveContainers.
		_, _ = c.api.ContainerRemove(ctx, created.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	}()
	if _, err := c.api.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return BuildExit{}, fmt.Errorf("start build container: %w", err)
	}
	logs, err := c.api.ContainerLogs(ctx, created.ID, client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Follow: true})
	if err != nil {
		return BuildExit{}, fmt.Errorf("build container logs: %w", err)
	}
	_, copyErr := stdcopy.StdCopy(out, out, logs)
	_ = logs.Close()
	if ctx.Err() != nil {
		return BuildExit{}, ctx.Err()
	}
	if copyErr != nil {
		return BuildExit{}, fmt.Errorf("copy build output: %w", copyErr)
	}
	wait := c.api.ContainerWait(ctx, created.ID, client.ContainerWaitOptions{})
	select {
	case err := <-wait.Error:
		return BuildExit{}, fmt.Errorf("wait for build container: %w", err)
	case <-wait.Result:
	}
	info, err := c.api.ContainerInspect(ctx, created.ID, client.ContainerInspectOptions{})
	if err != nil {
		return BuildExit{}, fmt.Errorf("inspect build container: %w", err)
	}
	if info.Container.State == nil {
		return BuildExit{}, errors.New("inspect build container: no state")
	}
	return BuildExit{Code: info.Container.State.ExitCode, OOMKilled: info.Container.State.OOMKilled}, nil
}

// BuildRemoveContainers removes the build containers left by earlier runs.
func (c *Client) BuildRemoveContainers(ctx context.Context) error {
	filters := make(client.Filters).Add("label", "forgecloud.managed=true", BuildRoleLabel+"="+BuildRole)
	list, err := c.api.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		return fmt.Errorf("list build containers: %w", err)
	}
	var failed []error
	for _, item := range list.Items {
		_, err := c.api.ContainerRemove(ctx, item.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if err != nil && !cerrdefs.IsNotFound(err) {
			failed = append(failed, fmt.Errorf("remove build container: %w", err))
		}
	}
	return errors.Join(failed...)
}

// BuildEnsureImage pulls a digest-pinned image unless it is present.
func (c *Client) BuildEnsureImage(ctx context.Context, ref string) error {
	_, err := c.api.ImageInspect(ctx, ref)
	if err == nil {
		return nil
	}
	if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect %s: %w", ref, err)
	}
	pull, err := c.api.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer pull.Close()
	if err := pull.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

// BuildEnsureVolume creates a ForgeCloud volume. It does nothing when the
// volume exists.
func (c *Client) BuildEnsureVolume(ctx context.Context, name string, labels map[string]string) error {
	if _, err := c.api.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: labels}); err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

// BuildImage is what the engine recorded about a loaded image.
type BuildImage struct {
	ID     string
	Labels map[string]string
}

// BuildLoadImage loads an image archive and inspects the expected tag.
func (c *Client) BuildLoadImage(ctx context.Context, archive io.Reader, tag string) (BuildImage, error) {
	res, err := c.api.ImageLoad(ctx, archive, client.ImageLoadWithQuiet(true))
	if err != nil {
		return BuildImage{}, fmt.Errorf("load image: %w", err)
	}
	defer res.Close()
	// The daemon reports failures inside a successful response.
	decoder := json.NewDecoder(res)
	for {
		var message struct {
			Error string `json:"error"`
		}
		if err := decoder.Decode(&message); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return BuildImage{}, fmt.Errorf("load image: %w", err)
		}
		if message.Error != "" {
			return BuildImage{}, fmt.Errorf("load image: %s", message.Error)
		}
	}
	image, err := c.api.ImageInspect(ctx, tag)
	if err != nil {
		return BuildImage{}, fmt.Errorf("inspect %s: %w", tag, err)
	}
	loaded := BuildImage{ID: image.ID}
	if image.Config != nil {
		loaded.Labels = image.Config.Labels
	}
	return loaded, nil
}

// EgressEnsureNetwork creates the IPv4 build bridge. An existing network of
// that name must have the same bridge, because the firewall rules name it.
func (c *Client) EgressEnsureNetwork(ctx context.Context, name, bridge string, subnet netip.Prefix) error {
	const bridgeOption = "com.docker.network.bridge.name"
	found, err := c.api.NetworkInspect(ctx, name, client.NetworkInspectOptions{})
	switch {
	case err == nil:
		if found.Network.Options[bridgeOption] != bridge || found.Network.EnableIPv6 {
			return fmt.Errorf("network %s exists with other settings, remove it", name)
		}
		return nil
	case !cerrdefs.IsNotFound(err):
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	ipv6 := false
	_, err = c.api.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver:     "bridge",
		EnableIPv6: &ipv6,
		IPAM:       &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet}}},
		Options: map[string]string{
			bridgeOption:                           bridge,
			"com.docker.network.bridge.enable_icc": "false",
		},
		Labels: map[string]string{"forgecloud.managed": "true"},
	})
	if err != nil && !cerrdefs.IsConflict(err) {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	return nil
}
