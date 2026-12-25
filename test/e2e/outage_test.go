//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// surviveServerKills kills the Control Plane with SIGKILL at several points of
// a deployment and keeps it down while the agent carries on. Every deployment
// must still end as succeeded, with its container the only one left.
func surviveServerKills(t *testing.T, c *client, app string, restart func(down time.Duration), serving func()) {
	t.Helper()
	// The states a deployment passes through. A quick phase can be over before
	// it is seen, so the kill waits for "this state or a later one".
	order := []string{"queued", "preparing", "building", "starting", "verifying", "routing", "succeeded"}
	c.call("PATCH", "/applications/"+app, object{"dockerfile_path": "Dockerfile"}, 200)
	for _, at := range []string{"queued", "building", "verifying", "routing"} {
		id := str(c.call("POST", "/applications/"+app+"/deployments", object{"type": "build"}, 202), "id")
		status := c.statusOf(id)
		seen := status()
		for deadline := time.Now().Add(5 * time.Minute); slices.Index(order, seen) < slices.Index(order, at); seen = status() {
			if seen == "failed" || seen == "cancelled" || time.Now().After(deadline) {
				t.Fatalf("deployment is %q before %s:\n%s", seen, at, c.logs(id))
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Logf("killing the Control Plane, wanted at %s, deployment is %s", at, seen)
		restart(20 * time.Second)
		c.finished(id, "succeeded")
		c.running(app, id)
		serving()
		// Caddy and the new version: no old, half-started or build container.
		eventually(t, time.Minute, "only the new container is left", func() (bool, any) {
			got := strings.Fields(output(t, nil, "docker", "ps", "-a", "--filter", "label=forgecloud.managed=true", "--format", "{{.Names}}"))
			slices.Sort(got)
			return slices.Equal(got, []string{"fc-" + id, "forgecloud-caddy"}), got
		})
	}
}
