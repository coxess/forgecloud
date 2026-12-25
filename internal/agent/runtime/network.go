package runtime

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/router"
)

// HostRoutes reads the IPv4 routes in the format of /proc/net/route, leaving
// out the default route.
func HostRoutes(path string) ([]netip.Prefix, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []netip.Prefix
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) < 8 {
			continue
		}
		dest, err1 := hexAddr(fields[1])
		mask, err2 := hexAddr(fields[7])
		if err1 != nil || err2 != nil {
			continue // the header
		}
		m := mask.As4()
		bits := 0
		for v := binary.BigEndian.Uint32(m[:]); v&0x8000_0000 != 0; v <<= 1 {
			bits++
		}
		if bits > 0 {
			out = append(out, netip.PrefixFrom(dest, bits))
		}
	}
	return out, scan.Err()
}

// hexAddr decodes the little-endian hex address of /proc/net/route.
func hexAddr(s string) (netip.Addr, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return netip.Addr{}, errors.New("not an address")
	}
	return netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]}), nil
}

// freeSubnet returns the first /26 of the pool that overlaps nothing in use.
func freeSubnet(pool netip.Prefix, used []netip.Prefix) (netip.Prefix, error) {
	base := pool.Masked().Addr().As4()
	start := binary.BigEndian.Uint32(base[:])
	for i := range uint32(1) << (26 - pool.Bits()) {
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], start+i*64)
		p := netip.PrefixFrom(netip.AddrFrom4(a), 26)
		if !slices.ContainsFunc(used, p.Overlaps) {
			return p, nil
		}
	}
	return netip.Prefix{}, fmt.Errorf("no free subnet in %s", pool)
}

// ensureNetwork creates a network with a subnet from the pool unless it exists.
func (r *Runtime) ensureNetwork(ctx context.Context, name string, labels map[string]string) error {
	r.netMu.Lock()
	defer r.netMu.Unlock()
	networks, err := r.o.Docker.Networks(ctx)
	if err != nil {
		return err
	}
	used, err := r.o.Routes()
	if err != nil {
		return fmt.Errorf("read host routes: %w", err)
	}
	for _, n := range networks {
		if n.Name == name {
			return nil
		}
		used = append(used, n.Subnets...)
	}
	subnet, err := freeSubnet(r.o.Subnets, used)
	if err != nil {
		return err
	}
	labels[LabelManaged] = "true"
	return r.o.Docker.CreateNetwork(ctx, name, subnet, labels)
}

// ensureProject creates the project's two networks and joins Caddy to the
// ingress one.
func (r *Runtime) ensureProject(ctx context.Context, project string) error {
	for _, name := range []string{projectNetwork(project), ingressNetwork(project)} {
		if err := r.ensureNetwork(ctx, name, map[string]string{LabelProject: project}); err != nil {
			return err
		}
	}
	if err := r.EnsureCaddy(ctx); err != nil {
		return err
	}
	return r.o.Docker.Connect(ctx, ingressNetwork(project), caddyName, nil)
}

// EnsureCaddy creates and starts the server's Caddy container, joins it to
// every ingress network and loads the routes whenever it has started anew. A
// load that fails is tried again on the next call and does not fail this one:
// switching traffic needs no load.
func (r *Runtime) EnsureCaddy(ctx context.Context) error {
	r.caddyMu.Lock()
	defer r.caddyMu.Unlock()
	admin, data := filepath.Join(r.o.Dir, "caddy", "admin"), filepath.Join(r.o.Dir, "caddy", "data")
	for dir, mode := range map[string]os.FileMode{r.upstreams.Dir: 0o755, admin: 0o700, data: 0o700} {
		if err := atomicfile.MkdirAll(dir, mode); err != nil {
			return err
		}
	}
	c, err := r.o.Docker.Inspect(ctx, caddyName)
	if errors.Is(err, dockerx.ErrNotFound) {
		if err := r.createCaddy(ctx, admin, data); err != nil {
			return err
		}
		c, err = r.o.Docker.Inspect(ctx, caddyName)
	}
	if err != nil {
		return err
	}
	if c.State != "running" {
		if err := r.o.Docker.Start(ctx, caddyName); err != nil {
			return err
		}
		if c, err = r.o.Docker.Inspect(ctx, caddyName); err != nil {
			return err
		}
	}
	networks, err := r.o.Docker.Networks(ctx)
	if err != nil {
		return err
	}
	for _, n := range networks {
		if _, joined := c.IPs[n.Name]; !joined && strings.HasPrefix(n.Name, "fc-ingress-") && n.Labels[LabelManaged] == "true" {
			if err := r.o.Docker.Connect(ctx, n.Name, caddyName, nil); err != nil {
				return err
			}
		}
	}
	if started := c.ID + " " + c.StartedAt; started != r.caddy {
		if err := r.o.Router.Reload(ctx); err != nil {
			r.o.Logger.Warn("load routes", "error", err)
			return nil
		}
		r.caddy = started
	}
	return nil
}

func (r *Runtime) createCaddy(ctx context.Context, admin, data string) error {
	if ok, err := r.o.Docker.ImageExists(ctx, CaddyImage); err != nil {
		return err
	} else if !ok {
		if err := r.o.Docker.PullImage(ctx, CaddyImage); err != nil {
			return err
		}
	}
	if err := r.ensureNetwork(ctx, edgeNetwork, map[string]string{}); err != nil {
		return err
	}
	// The first configuration only opens the admin socket. Afterwards --resume
	// restores the last one, even while the agent is down.
	boot := fmt.Sprintf(`{"admin":{"listen":"unix/%s/%s"}}`, router.CaddyAdminDir, router.AdminSocket)
	if err := atomicfile.Write(filepath.Join(admin, "boot.json"), []byte(boot), 0o600); err != nil {
		return err
	}
	return r.o.Docker.Create(ctx, dockerx.ContainerSpec{
		Name:    caddyName,
		Image:   CaddyImage,
		Cmd:     []string{"caddy", "run", "--resume", "--config", router.CaddyAdminDir + "/boot.json"},
		Env:     []string{"XDG_CONFIG_HOME=/data/config", "XDG_DATA_HOME=/data"},
		Labels:  map[string]string{LabelManaged: "true"},
		Network: edgeNetwork,
		CapAdd:  []string{"NET_BIND_SERVICE"},
		DNS:     r.dns(),
		// The directory, not single files, so that a rename is visible.
		Binds: []dockerx.Mount{
			{Source: r.upstreams.Dir, Target: router.CaddyUpstreamDir, ReadOnly: true},
			{Source: admin, Target: router.CaddyAdminDir},
			{Source: data, Target: "/data"},
		},
		PublishTCP: []uint16{80, 443},
	})
}
