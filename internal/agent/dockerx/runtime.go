package dockerx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// ErrNotFound means Docker has no such object.
var ErrNotFound = errors.New("docker object not found")

// Container is what the agent needs to know about one container.
type Container struct {
	ID      string
	Name    string
	ImageID string
	Labels  map[string]string
	// State is Docker's word: created, running, restarting, exited, dead.
	State        string
	ExitCode     int
	RestartCount int
	// StartedAt changes whenever the container starts again.
	StartedAt string
	// IPs maps a network name to the container's address on it.
	IPs map[string]netip.Addr
}

// ContainerSpec is the closed set of options the agent sets. Privileged mode,
// host networking and devices cannot be expressed.
type ContainerSpec struct {
	Name, Image string
	Cmd         []string
	Env         []string
	Labels      map[string]string
	Network     string
	Aliases     []string
	MemoryBytes int64 // no swap beyond it
	NanoCPUs    int64
	PidsLimit   int64
	CapAdd      []string // all others are dropped
	DNS         []netip.Addr
	Sysctls     map[string]string
	Volumes     []Mount
	// Binds and PublishTCP are used for Caddy only.
	Binds      []Mount
	PublishTCP []uint16
}

// Mount is a named volume or a host directory at Target.
type Mount struct {
	Source, Target string
	ReadOnly       bool
}

// Network is a Docker network and its subnets.
type Network struct {
	Name    string
	Subnets []netip.Prefix
	Labels  map[string]string
}

// Image is a local image.
type Image struct {
	ID      string
	Tags    []string
	Labels  map[string]string
	Created time.Time
}

func notFound(err error) error {
	if cerrdefs.IsNotFound(err) {
		return fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	return err
}

// Networks lists all networks.
func (c *Client) Networks(ctx context.Context) ([]Network, error) {
	res, err := c.api.NetworkList(ctx, client.NetworkListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	out := make([]Network, 0, len(res.Items))
	for _, n := range res.Items {
		item := Network{Name: n.Name, Labels: n.Labels}
		for _, cfg := range n.IPAM.Config {
			item.Subnets = append(item.Subnets, cfg.Subnet)
		}
		out = append(out, item)
	}
	return out, nil
}

// CreateNetwork creates an IPv4 bridge network.
func (c *Client) CreateNetwork(ctx context.Context, name string, subnet netip.Prefix, labels map[string]string) error {
	ipv6 := false
	_, err := c.api.NetworkCreate(ctx, name, client.NetworkCreateOptions{
		Driver:     "bridge",
		EnableIPv6: &ipv6,
		IPAM:       &network.IPAM{Config: []network.IPAMConfig{{Subnet: subnet}}},
		Labels:     labels,
	})
	if err != nil {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	return nil
}

// Connect attaches a container to a network. Doing it twice is not an error.
func (c *Client) Connect(ctx context.Context, networkName, containerName string, aliases []string) error {
	_, err := c.api.NetworkConnect(ctx, networkName, client.NetworkConnectOptions{
		Container:      containerName,
		EndpointConfig: &network.EndpointSettings{Aliases: aliases},
	})
	if err != nil {
		if got, ierr := c.Inspect(ctx, containerName); ierr == nil {
			if _, ok := got.IPs[networkName]; ok {
				return nil
			}
		}
		return fmt.Errorf("connect %s to %s: %w", containerName, networkName, notFound(err))
	}
	return nil
}

// Create creates a container without starting it.
func (c *Client) Create(ctx context.Context, s ContainerSpec) error {
	cfg := &container.Config{Image: s.Image, Cmd: s.Cmd, Env: s.Env, Labels: s.Labels}
	host := &container.HostConfig{
		NetworkMode:   container.NetworkMode(s.Network),
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		CapDrop:       []string{"ALL"},
		CapAdd:        s.CapAdd,
		SecurityOpt:   []string{"no-new-privileges"},
		LogConfig:     container.LogConfig{Type: "local", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
		DNS:           s.DNS,
		Sysctls:       s.Sysctls,
	}
	host.Memory, host.MemorySwap, host.NanoCPUs = s.MemoryBytes, s.MemoryBytes, s.NanoCPUs
	if s.PidsLimit > 0 {
		host.PidsLimit = &s.PidsLimit
	}
	for _, m := range s.Volumes {
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeVolume, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	for _, m := range s.Binds {
		host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeBind, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	if len(s.PublishTCP) > 0 {
		cfg.ExposedPorts = network.PortSet{}
		host.PortBindings = network.PortMap{}
		for _, p := range s.PublishTCP {
			port, ok := network.PortFrom(p, network.TCP)
			if !ok {
				return fmt.Errorf("invalid port %d", p)
			}
			cfg.ExposedPorts[port] = struct{}{}
			host.PortBindings[port] = []network.PortBinding{{HostPort: strconv.Itoa(int(p))}}
		}
	}
	_, err := c.api.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name:       s.Name,
		Config:     cfg,
		HostConfig: host,
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			s.Network: {Aliases: s.Aliases},
		}},
	})
	if err != nil {
		return fmt.Errorf("create container %s: %w", s.Name, notFound(err))
	}
	return nil
}

// Start starts a container.
func (c *Client) Start(ctx context.Context, name string) error {
	if _, err := c.api.ContainerStart(ctx, name, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start %s: %w", name, notFound(err))
	}
	return nil
}

// Stop sends SIGTERM, waits for grace and then kills. A stopped container is
// left as it is.
func (c *Client) Stop(ctx context.Context, name string, grace time.Duration) error {
	seconds := int(grace / time.Second)
	_, err := c.api.ContainerStop(ctx, name, client.ContainerStopOptions{Timeout: &seconds})
	if err != nil && !cerrdefs.IsNotModified(err) {
		return fmt.Errorf("stop %s: %w", name, notFound(err))
	}
	return nil
}

// Restart restarts a container with its existing configuration.
func (c *Client) Restart(ctx context.Context, name string, grace time.Duration) error {
	seconds := int(grace / time.Second)
	if _, err := c.api.ContainerRestart(ctx, name, client.ContainerRestartOptions{Timeout: &seconds}); err != nil {
		return fmt.Errorf("restart %s: %w", name, notFound(err))
	}
	return nil
}

// Remove deletes a container, running or not. A missing one is not an error.
func (c *Client) Remove(ctx context.Context, name string) error {
	_, err := c.api.ContainerRemove(ctx, name, client.ContainerRemoveOptions{Force: true})
	if err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return nil
}

// Inspect returns one container, or ErrNotFound.
func (c *Client) Inspect(ctx context.Context, name string) (Container, error) {
	res, err := c.api.ContainerInspect(ctx, name, client.ContainerInspectOptions{})
	if err != nil {
		return Container{}, fmt.Errorf("inspect %s: %w", name, notFound(err))
	}
	in := res.Container
	out := Container{ID: in.ID, Name: strings.TrimPrefix(in.Name, "/"), ImageID: in.Image, RestartCount: in.RestartCount, IPs: map[string]netip.Addr{}}
	if in.Config != nil {
		out.Labels = in.Config.Labels
	}
	if in.State != nil {
		out.State, out.ExitCode = string(in.State.Status), in.State.ExitCode
		out.StartedAt = in.State.StartedAt
	}
	if in.NetworkSettings != nil {
		for name, ep := range in.NetworkSettings.Networks {
			if ep != nil {
				out.IPs[name] = ep.IPAddress
			}
		}
	}
	return out, nil
}

// List returns every container carrying the label key=value, stopped ones too.
func (c *Client) List(ctx context.Context, key, value string) ([]Container, error) {
	res, err := c.api.ContainerList(ctx, client.ContainerListOptions{
		All: true, Filters: make(client.Filters).Add("label", key+"="+value),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var out []Container
	for _, item := range res.Items {
		full, err := c.Inspect(ctx, item.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, full)
	}
	return out, nil
}

// Logs reads a container's output. With follow it returns when ctx ends or the
// container stops. The writers receive the two streams.
func (c *Client) Logs(ctx context.Context, name string, tail int, follow bool, stdout, stderr io.Writer) error {
	res, err := c.api.ContainerLogs(ctx, name, client.ContainerLogsOptions{
		ShowStdout: true, ShowStderr: true, Follow: follow, Tail: strconv.Itoa(tail),
	})
	if err != nil {
		return fmt.Errorf("logs of %s: %w", name, notFound(err))
	}
	defer res.Close()
	if _, err := stdcopy.StdCopy(stdout, stderr, res); err != nil && ctx.Err() == nil {
		return fmt.Errorf("logs of %s: %w", name, err)
	}
	return nil
}

// CreateVolume creates a named volume. An existing one is kept.
func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	if _, err := c.api.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: labels}); err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

// RemoveVolume deletes a volume. A missing one is not an error.
func (c *Client) RemoveVolume(ctx context.Context, name string) error {
	if _, err := c.api.VolumeRemove(ctx, name, client.VolumeRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove volume %s: %w", name, err)
	}
	return nil
}

// ImageExists reports whether the image ID or reference is present.
func (c *Client) ImageExists(ctx context.Context, ref string) (bool, error) {
	_, err := c.api.ImageInspect(ctx, ref)
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect image %s: %w", ref, err)
	}
	return true, nil
}

// PullImage pulls a public image and waits for the pull to finish.
func (c *Client) PullImage(ctx context.Context, ref string) error {
	res, err := c.api.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	if err := res.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

// Images lists images carrying the label key=value.
func (c *Client) Images(ctx context.Context, key, value string) ([]Image, error) {
	res, err := c.api.ImageList(ctx, client.ImageListOptions{Filters: make(client.Filters).Add("label", key+"="+value)})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	out := make([]Image, 0, len(res.Items))
	for _, i := range res.Items {
		out = append(out, Image{ID: i.ID, Tags: i.RepoTags, Labels: i.Labels, Created: time.Unix(i.Created, 0)})
	}
	return out, nil
}

// RemoveImage removes an image that no container uses. A missing one is not an
// error.
func (c *Client) RemoveImage(ctx context.Context, id string) error {
	if _, err := c.api.ImageRemove(ctx, id, client.ImageRemoveOptions{}); err != nil && !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("remove image %s: %w", id, err)
	}
	return nil
}
