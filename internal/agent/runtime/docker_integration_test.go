//go:build dockerintegration

// This test changes the host: it creates containers, networks and firewall
// rules and publishes ports 80 and 443. It needs root and a Docker Engine, and
// is meant for a disposable CI runner (.github/workflows/runtime.yml).
package runtime_test

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coxess/forgecloud/internal/agent/dockerx"
	"github.com/coxess/forgecloud/internal/agent/egress"
	"github.com/coxess/forgecloud/internal/agent/router"
	"github.com/coxess/forgecloud/internal/agent/runtime"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

const host = "app.localhost" // Caddy issues its own certificate for .localhost

type testReport struct{ t *testing.T }

func (r testReport) Phase(p agentv1.DeploymentPhase) error { r.t.Log(p); return nil }
func (r testReport) System(m string)                       { r.t.Log(m) }
func (r testReport) Output(agentv1.LogStream) io.Writer    { return r }
func (r testReport) Write(p []byte) (int, error)           { r.t.Logf("output: %s", p); return len(p), nil }

func command(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// image builds a web server that answers with version and returns its ID.
func image(t *testing.T, version, cmd string) string {
	t.Helper()
	dockerfile := fmt.Sprintf("FROM busybox:1.37\nRUN mkdir /www && echo %s > /www/index.html\nCMD %s\n", version, cmd)
	return command(t, dockerfile, "docker", "build", "-q", "-")
}

var client = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
	TLSClientConfig:   &tls.Config{ServerName: host, InsecureSkipVerify: true},
	DisableKeepAlives: true,
}}

// get requests the application through Caddy.
func get() (string, error) {
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1/", nil)
	if err != nil {
		return "", err
	}
	req.Host = host
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("status %d", res.StatusCode)
	}
	return strings.TrimSpace(string(body)), err
}

func waitFor(t *testing.T, version string) {
	t.Helper()
	var body string
	var err error
	for range 60 {
		if body, err = get(); body == version {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("want %q through Caddy, got %q, %v", version, body, err)
}

// watch requests the application until the returned function is called, which
// reports failed requests and the versions seen.
func watch() func() (failures []error, seen map[string]int) {
	stop, done := make(chan struct{}), make(chan struct{})
	var failures []error
	seen := map[string]int{}
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if body, err := get(); err != nil {
				failures = append(failures, err)
			} else {
				seen[body]++
			}
		}
	}()
	return func() ([]error, map[string]int) {
		close(stop)
		<-done
		return failures, seen
	}
}

func TestRolloutOnDocker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	docker, err := dockerx.New(dockerx.DefaultSocket)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	state, err := runtime.OpenState(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	routes := &router.Router{Store: state, Load: router.SocketLoader(filepath.Join(dir, "caddy", "admin", router.AdminSocket))}
	r, err := runtime.New(runtime.Options{
		Docker: docker, State: state, Router: routes, Dir: dir,
		Subnets: netip.MustParsePrefix("10.213.0.0/16"),
		Guard:   egress.New(docker, nil).EnsureApps,
		Logger:  slog.New(slog.NewTextHandler(os.Stderr, nil)),
		Timings: runtime.Timings{Probe: 500 * time.Millisecond, Drain: time.Second, StopGrace: 2 * time.Second},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("sh", "-c", "docker ps -a; docker network ls; docker logs --tail 100 forgecloud-caddy").CombinedOutput()
			t.Logf("%s", out)
		}
		_ = exec.Command("sh", "-c", "docker rm -f $(docker ps -aq --filter label=forgecloud.managed=true)").Run()
		_ = exec.Command("sh", "-c", "docker network rm $(docker network ls -q --filter label=forgecloud.managed=true)").Run()
	})

	const serve = "httpd -f -p $PORT -h /www"
	v1, v2 := image(t, "v1", serve), image(t, "v2", serve)
	crashes, silent := image(t, "bad", "exit 3"), image(t, "bad", "sleep 600")
	deploy := func(id, img string) error {
		warnings, err := r.Deploy(ctx, &agentv1.DeploySpec{
			DeploymentId: id, ApplicationId: "app1", ProjectId: "proj1", ApplicationSlug: "web",
			Runtime: &agentv1.RuntimeSpec{ContainerPort: 8080, HealthPath: "/", HealthTimeoutSeconds: 15},
		}, img, testReport{t})
		if len(warnings) > 0 {
			t.Errorf("%s: warnings %v", id, warnings)
		}
		return err
	}

	// Networks, Caddy, health gate and the first route.
	if err := deploy("dep1", v1); err != nil {
		t.Fatal(err)
	}
	snapshot := &agentv1.RouteSnapshot{Generation: 1, Routes: []*agentv1.Route{{Hostname: host, ApplicationId: "app1"}}}
	applied := routes.Apply(ctx, snapshot)
	for i := 0; applied.GetError() != "" && i < 20; i++ { // Caddy may still be starting
		time.Sleep(500 * time.Millisecond)
		applied = routes.Apply(ctx, snapshot)
	}
	if applied.GetError() != "" {
		t.Fatal(applied.GetError())
	}
	waitFor(t, "v1")

	// The upstream switch loses no request.
	finish := watch()
	err = deploy("dep2", v2)
	time.Sleep(time.Second)
	failures, seen := finish()
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) > 0 || seen["v1"] == 0 || seen["v2"] == 0 {
		t.Errorf("during the switch: %d failures %v, versions %v", len(failures), failures, seen)
	}
	waitFor(t, "v2")

	// A failed deployment keeps the old version serving.
	for id, img := range map[string]string{"dep3": crashes, "dep4": silent} {
		finish := watch()
		err := deploy(id, img)
		failures, seen := finish()
		if err == nil {
			t.Fatalf("%s: a broken image was deployed", id)
		}
		t.Log(id, err)
		if len(failures) > 0 || len(seen) != 1 || seen["v2"] == 0 {
			t.Errorf("%s: %d failures %v, versions %v", id, len(failures), failures, seen)
		}
		if _, err := docker.Inspect(ctx, "fc-"+id); err == nil {
			t.Errorf("%s: the failed container was left behind", id)
		}
	}

	// Continuous health: three failed probes, and the container is left alone.
	command(t, "", "docker", "exec", "fc-dep2", "rm", "/www/index.html")
	for range 3 {
		r.CheckHealth(ctx)
	}
	wantStatus := func(want agentv1.ApplicationStatus) {
		t.Helper()
		if got := r.Containers(ctx); len(got) != 1 || got[0].GetStatus() != want {
			t.Errorf("status %v, want %s", got, want)
		}
	}
	wantStatus(agentv1.ApplicationStatus_APPLICATION_STATUS_UNHEALTHY)

	// Image retention: the active image and the 5 successful ones before it.
	var images []string
	for i := range 7 {
		id := fmt.Sprintf("keep%d", i)
		dockerfile := fmt.Sprintf("FROM busybox:1.37\nLABEL forgecloud.managed=true\nRUN mkdir /www && echo %s > /www/index.html\nCMD trap 'exit 0' TERM; httpd -f -p $PORT -h /www & wait\n", id)
		img := command(t, dockerfile, "docker", "build", "-q", "-t", "forgecloud/app1:"+id, "-")
		images = append(images, img)
		if err := deploy(id, img); err != nil {
			t.Fatal(err)
		}
	}
	for i, img := range images {
		ok, err := docker.ImageExists(ctx, img)
		if err != nil || ok != (i > 0) {
			t.Errorf("image %d present: %v %v", i, ok, err)
		}
	}
	// A rollback to a retained image works.
	if err := deploy("back", images[1]); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "keep1")

	if err := r.Stop(ctx, "app1"); err != nil {
		t.Fatal(err)
	}
	wantStatus(agentv1.ApplicationStatus_APPLICATION_STATUS_STOPPED)
	if _, err := get(); err == nil || err.Error() != "status 503" {
		t.Errorf("a stopped application answers %v", err)
	}
	if err := r.Start(ctx, "app1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "keep1")
	if err := r.RemoveApplication(ctx, "app1", nil); err != nil {
		t.Fatal(err)
	}
	if left := command(t, "", "docker", "ps", "-aq", "--filter", "label=forgecloud.application_id=app1"); left != "" {
		t.Error("containers left", left)
	}
	if left := command(t, "", "docker", "images", "-q", "forgecloud/app1"); left != "" {
		t.Error("images left", left)
	}
}
