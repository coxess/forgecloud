//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// surviveOutages kills the Control Plane and the agent with SIGKILL during
// deployments (Q-05, Q-07). The application is requested all the time and must
// answer every request, and only the newest successful container may be left.
func surviveOutages(t *testing.T, c *client, app, active string, restart func(down time.Duration),
	page func() (int, string, error)) {
	t.Helper()
	c.call("PATCH", "/applications/"+app, object{"dockerfile_path": "Dockerfile"}, 200)

	stop, result := make(chan struct{}), make(chan []string, 1)
	go func() {
		var bad []string
		for {
			if code, body, err := page(); code != 200 || body != "hello from version 1" {
				bad = append(bad, fmt.Sprint(time.Now().Format(time.TimeOnly), " ", code, " ", body, " ", err))
			}
			select {
			case <-stop:
				result <- bad
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	}()
	defer func() {
		close(stop)
		if bad := <-result; len(bad) > 0 {
			t.Errorf("%d requests failed during the outages, first: %s", len(bad), bad[0])
		}
	}()

	deploy := func() string {
		t.Helper()
		return str(c.call("POST", "/applications/"+app+"/deployments", object{"type": "build"}, 202), "id")
	}
	// The states a deployment passes through. A quick phase can be over before
	// it is seen, so a kill waits for "this state or a later one".
	order := []string{"queued", "preparing", "building", "starting", "verifying", "routing", "succeeded"}
	reach := func(id, at string) string {
		t.Helper()
		status := c.statusOf(id)
		seen := status()
		for deadline := time.Now().Add(5 * time.Minute); slices.Index(order, seen) < slices.Index(order, at); seen = status() {
			if seen == "failed" || seen == "cancelled" || time.Now().After(deadline) {
				t.Fatalf("deployment is %q before %s:\n%s", seen, at, c.logs(id))
			}
			time.Sleep(50 * time.Millisecond)
		}
		return seen
	}
	only := func(id string) {
		t.Helper()
		active = id
		c.running(app, id)
		eventually(t, time.Minute, "only Caddy and the active container are left", func() (bool, any) {
			got := strings.Fields(output(t, nil, "docker", "ps", "-a",
				"--filter", "label=forgecloud.managed=true", "--format", "{{.Names}}"))
			slices.Sort(got)
			return slices.Equal(got, []string{"fc-" + id, "forgecloud-caddy"}), got
		})
	}
	succeeds := func(id string) {
		t.Helper()
		c.finished(id, "succeeded")
		only(id)
	}

	for _, at := range []string{"queued", "building", "verifying", "routing"} {
		id := deploy()
		seen := reach(id, at)
		t.Logf("killing the Control Plane, wanted at %s, deployment is %s", at, seen)
		restart(20 * time.Second)
		succeeds(id)
	}

	t.Log("killing the Control Plane with a deployment the agent has not seen")
	run(t, nil, "systemctl", "stop", "forgecloud-agent")
	id := deploy()
	restart(time.Second)
	run(t, nil, "systemctl", "start", "forgecloud-agent")
	succeeds(id)

	// systemd starts a killed agent again.
	killAgent := func() {
		t.Helper()
		run(t, nil, "systemctl", "kill", "--signal=KILL", "forgecloud-agent")
	}
	t.Log("killing the idle agent")
	killAgent()
	time.Sleep(15 * time.Second)
	only(active)

	for _, at := range []string{"building", "verifying", "routing"} {
		previous := active
		id := deploy()
		seen := reach(id, at)
		t.Logf("killing the agent, wanted at %s, deployment is %s", at, seen)
		killAgent()
		var d object
		eventually(t, 5*time.Minute, "the interrupted deployment ends", func() (bool, any) {
			d = c.call("GET", "/deployments/"+id, nil, 200)
			return d["status"] == "succeeded" || d["status"] == "failed", d
		})
		if d["status"] == "succeeded" {
			only(id)
			continue
		}
		if code := str(d, "error", "code"); code != "agent_interrupted" {
			t.Fatalf("the interrupted deployment failed with %q: %v", code, d)
		}
		only(previous)
	}
}
