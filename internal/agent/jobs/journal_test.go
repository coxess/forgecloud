package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/coxess/forgecloud/internal/agent/connection"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// The connection package is what reports the journal.
var _ connection.Journal = (*Journal)(nil)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func open(t *testing.T) (*Journal, string, *clock) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "jobs")
	c := &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	j, err := Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	return j, dir, c
}

func deploy(id string) *agentv1.JobOffer {
	return &agentv1.JobOffer{
		JobId:    id,
		ServerId: "srv-1",
		NotAfter: timestamppb.New(time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC)),
		Spec: &agentv1.JobOffer_Deploy{Deploy: &agentv1.DeploySpec{
			ApplicationId: "app-1",
			DeploymentId:  "dep-1",
			Source: &agentv1.GitSource{
				Url: "https://git.example.com/canary-url.git", Username: "canary-user", Token: "canary-token",
			},
			Runtime: &agentv1.RuntimeSpec{Env: []*agentv1.EnvVar{{Key: "CANARY_KEY", Value: "canary-value"}}},
		}},
	}
}

func succeeded(id string) *agentv1.JobResult {
	return &agentv1.JobResult{JobId: id, Outcome: agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED, ImageId: "sha256:abc", Warnings: []string{"w"}}
}

func TestJournalLifecycle(t *testing.T) {
	j, dir, c := open(t)
	entry, existed, err := j.Accept(deploy("job-1"))
	if err != nil || existed {
		t.Fatal(existed, err)
	}
	if entry.Kind != KindDeploy || entry.ApplicationID != "app-1" || entry.DeploymentID != "dep-1" ||
		!entry.AcceptedAt.Equal(c.t) || entry.NotAfter.IsZero() {
		t.Errorf("entry %+v", entry)
	}
	if err := j.SetPhase("job-1", agentv1.DeploymentPhase_DEPLOYMENT_PHASE_BUILDING, "abc123"); err != nil {
		t.Fatal(err)
	}
	if err := j.SetPhase("job-1", agentv1.DeploymentPhase_DEPLOYMENT_PHASE_STARTING, ""); err != nil {
		t.Fatal(err)
	}
	wantInventory(t, j, &agentv1.JobState{JobId: "job-1"})
	wantResults(t, j)
	// Not finished, so nothing to acknowledge.
	if err := j.Ack("job-1"); err != nil {
		t.Fatal(err)
	}

	if err := j.Finish(succeeded("job-1")); err != nil {
		t.Fatal(err)
	}
	// The first result stands.
	if err := j.Finish(&agentv1.JobResult{JobId: "job-1", Outcome: agentv1.JobOutcome_JOB_OUTCOME_FAILED}); err != nil {
		t.Fatal(err)
	}
	wantInventory(t, j, &agentv1.JobState{JobId: "job-1", Outcome: agentv1.JobOutcome_JOB_OUTCOME_SUCCEEDED})
	wantResults(t, j, succeeded("job-1"))

	// The same offer again runs nothing.
	stored, existed, err := j.Accept(deploy("job-1"))
	if err != nil || !existed || stored.CommitSHA != "abc123" || stored.Phase != "DEPLOYMENT_PHASE_STARTING" || stored.Result == nil {
		t.Errorf("repeated offer: %+v, %v, %v", stored, existed, err)
	}

	// A restart keeps everything.
	j, err = Open(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	wantResults(t, j, succeeded("job-1"))
	if err := j.Ack("job-1"); err != nil {
		t.Fatal(err)
	}
	wantInventory(t, j)
	wantResults(t, j)

	c.t = c.t.Add(Retention - time.Second)
	if err := j.Prune(); err != nil {
		t.Fatal(err)
	}
	if _, existed, _ := j.Accept(deploy("job-1")); !existed {
		t.Fatal("pruned too early")
	}
	c.t = c.t.Add(time.Second)
	if err := j.Prune(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "job-1.json")); !os.IsNotExist(err) {
		t.Errorf("not pruned: %v", err)
	}
}

func wantInventory(t *testing.T, j *Journal, want ...*agentv1.JobState) {
	t.Helper()
	got, err := j.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("inventory %v, want %v", got, want)
	}
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("inventory %v, want %v", got[i], want[i])
		}
	}
}

func wantResults(t *testing.T, j *Journal, want ...*agentv1.JobResult) {
	t.Helper()
	got, err := j.UnackedResults()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("results %v, want %v", got, want)
	}
	for i := range want {
		if !proto.Equal(got[i], want[i]) {
			t.Errorf("result %v, want %v", got[i], want[i])
		}
	}
}

func TestJournalHoldsNoSecrets(t *testing.T) {
	j, dir, _ := open(t)
	if _, _, err := j.Accept(deploy("job-1")); err != nil {
		t.Fatal(err)
	}
	if err := j.Finish(succeeded("job-1")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("directory %v, %v", info.Mode(), err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(data)), "canary") {
			t.Errorf("%s holds a secret: %s", f.Name(), data)
		}
		info, err := f.Info()
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s has mode %v", f.Name(), info.Mode())
		}
	}
}

func TestEveryKindOfJob(t *testing.T) {
	j, _, _ := open(t)
	offers := map[string]*agentv1.JobOffer{
		KindDeploy:            {Spec: &agentv1.JobOffer_Deploy{Deploy: &agentv1.DeploySpec{ApplicationId: "a"}}},
		KindStart:             {Spec: &agentv1.JobOffer_Start{Start: &agentv1.StartSpec{ApplicationId: "a"}}},
		KindStop:              {Spec: &agentv1.JobOffer_Stop{Stop: &agentv1.StopSpec{ApplicationId: "a"}}},
		KindRestart:           {Spec: &agentv1.JobOffer_Restart{Restart: &agentv1.RestartSpec{ApplicationId: "a"}}},
		KindRemoveApplication: {Spec: &agentv1.JobOffer_RemoveApplication{RemoveApplication: &agentv1.RemoveApplicationSpec{ApplicationId: "a"}}},
		KindRemoveVolume:      {Spec: &agentv1.JobOffer_RemoveVolume{RemoveVolume: &agentv1.RemoveVolumeSpec{ApplicationId: "a"}}},
	}
	for kind, offer := range offers {
		offer.JobId = "job-" + kind
		e, _, err := j.Accept(offer)
		if err != nil || e.Kind != kind || e.ApplicationID != "a" {
			t.Errorf("%s: %+v, %v", kind, e, err)
		}
	}
	if _, _, err := j.Accept(&agentv1.JobOffer{JobId: "job-x"}); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestJournalRefusesUnsafeInput(t *testing.T) {
	j, _, _ := open(t)
	for _, id := range []string{"", ".", "..", "../x", "a/b", ".hidden", strings.Repeat("a", 129)} {
		if _, _, err := j.Accept(deploy(id)); err == nil {
			t.Errorf("job ID %q accepted", id)
		}
		if err := j.SetPhase(id, 0, ""); err == nil {
			t.Errorf("phase for job ID %q", id)
		}
	}
	if err := j.SetPhase("job-9", 0, ""); !errors.Is(err, ErrUnknownJob) {
		t.Errorf("phase of an unknown job: %v", err)
	}
	if err := j.Finish(succeeded("job-9")); !errors.Is(err, ErrUnknownJob) {
		t.Errorf("result of an unknown job: %v", err)
	}
	if err := j.Finish(&agentv1.JobResult{JobId: "job-9"}); err == nil {
		t.Error("result without outcome")
	}
	if err := j.Ack("job-9"); err != nil {
		t.Errorf("acknowledgement of an unknown job: %v", err)
	}
}

func TestJournalSkipsDamagedEntries(t *testing.T) {
	j, dir, c := open(t)
	if _, _, err := j.Accept(deploy("job-1")); err != nil {
		t.Fatal(err)
	}
	damaged := map[string]string{
		"job-2.json":          "{",
		"job-3.json":          `{"job_id":"job-4"}`,
		"job-5.json":          `{"job_id":"job-5","result":{"outcome":"NOT_AN_OUTCOME"}}`,
		"notes.txt":           "ignored",
		".job-6.json.tmp-123": "left by a crash",
	}
	for name, content := range damaged {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	states, err := j.Inventory()
	if len(states) != 1 || states[0].GetJobId() != "job-1" || err == nil {
		t.Errorf("%v, %v", states, err)
	}
	for _, name := range []string{"job-2", "job-3", "job-5"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the error does not name %s: %v", name, err)
		}
	}
	if results, err := j.UnackedResults(); len(results) != 0 || err == nil {
		t.Errorf("%v, %v", results, err)
	}
	if _, _, err := j.Accept(deploy("job-2")); err == nil {
		t.Error("a damaged entry must not look unknown, or the job could run twice")
	}
	if _, err := Open(dir, c.now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".job-6.json.tmp-123")); !os.IsNotExist(err) {
		t.Error("temporary file kept")
	}
}

func TestJournalIsSafeForConcurrentUse(t *testing.T) {
	j, _, _ := open(t)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			id := string(rune('a' + i))
			if _, _, err := j.Accept(deploy(id)); err != nil {
				t.Error(err)
			}
			if err := j.Finish(succeeded(id)); err != nil {
				t.Error(err)
			}
			if _, err := j.Inventory(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	results, err := j.UnackedResults()
	if err != nil || len(results) != 8 {
		t.Errorf("%d results, %v", len(results), err)
	}
}

func TestOpenDefaultsAndErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(file, "jobs"), nil); err == nil {
		t.Error("opened a journal below a file")
	}
	j, err := Open(filepath.Join(t.TempDir(), "jobs"), nil)
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := j.Accept(deploy("job-1"))
	if err != nil || time.Since(e.AcceptedAt) > time.Minute {
		t.Errorf("%v, %v", e.AcceptedAt, err)
	}
}
