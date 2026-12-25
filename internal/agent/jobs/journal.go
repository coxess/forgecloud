// Package jobs is the agent's job journal: one file per job, holding what is
// needed to report its outcome and nothing secret. See
// docs/02-architecture/remote-agent.md#job-execution.
package jobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
)

// Retention is how long an acknowledged job is kept.
const Retention = 7 * 24 * time.Hour

// The kinds of job, one per operation of the protocol.
const (
	KindDeploy            = "deploy"
	KindStart             = "start"
	KindStop              = "stop"
	KindRestart           = "restart"
	KindRemoveApplication = "remove_application"
	KindRemoveVolume      = "remove_volume"
)

// ErrUnknownJob means the journal has no such job.
var ErrUnknownJob = errors.New("job is not in the journal")

var jobID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// Entry is one journaled job. It deliberately has no field for anything else in
// an offer, which carries Git tokens and environment values.
type Entry struct {
	JobID         string    `json:"job_id"`
	Kind          string    `json:"kind"`
	ApplicationID string    `json:"application_id,omitempty"`
	DeploymentID  string    `json:"deployment_id,omitempty"`
	NotAfter      time.Time `json:"not_after,omitzero"`
	AcceptedAt    time.Time `json:"accepted_at"`
	Phase         string    `json:"phase,omitempty"`
	CommitSHA     string    `json:"commit_sha,omitempty"`
	// Result is the JobResult in protobuf JSON, absent while the job runs.
	Result         json.RawMessage `json:"result,omitempty"`
	AcknowledgedAt time.Time       `json:"acknowledged_at,omitzero"`
}

// Journal stores entries in a directory readable by root only.
type Journal struct {
	dir string
	now func() time.Time
	mu  sync.Mutex
}

// Open prepares the directory and removes what an interrupted write left. A nil
// now means time.Now.
func Open(dir string, now func() time.Time) (*Journal, error) {
	if now == nil {
		now = time.Now
	}
	if err := atomicfile.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create job journal: %w", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("open job journal: %w", err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name(), ".") && strings.Contains(f.Name(), ".tmp-") {
			if err := atomicfile.Remove(filepath.Join(dir, f.Name())); err != nil {
				return nil, fmt.Errorf("clean job journal: %w", err)
			}
		}
	}
	return &Journal{dir: dir, now: now}, nil
}

// Accept journals a job before it is accepted. For a job already there it
// returns the stored entry and true, so that it does not run twice.
func (j *Journal) Accept(offer *agentv1.JobOffer) (Entry, bool, error) {
	entry, err := entryFor(offer)
	if err != nil {
		return Entry{}, false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	stored, err := j.read(entry.JobID)
	if err == nil {
		return stored, true, nil
	}
	if !errors.Is(err, ErrUnknownJob) {
		return Entry{}, false, err
	}
	entry.AcceptedAt = j.now().UTC()
	return entry, false, j.write(entry)
}

// Get returns a journaled job, or ErrUnknownJob.
func (j *Journal) Get(id string) (Entry, error) {
	if !jobID.MatchString(id) {
		return Entry{}, fmt.Errorf("invalid job ID %q", id)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.read(id)
}

// Unfinished lists jobs without a result, oldest first.
func (j *Journal) Unfinished() ([]Entry, error) {
	entries, err := j.entries()
	return slices.DeleteFunc(entries, func(e Entry) bool { return e.Result != nil }), err
}

// entryFor copies the parts of an offer that may be stored.
func entryFor(offer *agentv1.JobOffer) (Entry, error) {
	e := Entry{JobID: offer.GetJobId()}
	if !jobID.MatchString(e.JobID) {
		return Entry{}, fmt.Errorf("invalid job ID %q", e.JobID)
	}
	if offer.GetNotAfter() != nil {
		e.NotAfter = offer.GetNotAfter().AsTime()
	}
	switch spec := offer.GetSpec().(type) {
	case *agentv1.JobOffer_Deploy:
		e.Kind, e.ApplicationID, e.DeploymentID = KindDeploy, spec.Deploy.GetApplicationId(), spec.Deploy.GetDeploymentId()
	case *agentv1.JobOffer_Start:
		e.Kind, e.ApplicationID = KindStart, spec.Start.GetApplicationId()
	case *agentv1.JobOffer_Stop:
		e.Kind, e.ApplicationID = KindStop, spec.Stop.GetApplicationId()
	case *agentv1.JobOffer_Restart:
		e.Kind, e.ApplicationID = KindRestart, spec.Restart.GetApplicationId()
	case *agentv1.JobOffer_RemoveApplication:
		e.Kind, e.ApplicationID = KindRemoveApplication, spec.RemoveApplication.GetApplicationId()
	case *agentv1.JobOffer_RemoveVolume:
		e.Kind, e.ApplicationID = KindRemoveVolume, spec.RemoveVolume.GetApplicationId()
	default:
		return Entry{}, errors.New("unsupported job type")
	}
	return e, nil
}

// SetPhase records a phase before it is reported.
func (j *Journal) SetPhase(id string, phase agentv1.DeploymentPhase, commitSHA string) error {
	return j.update(id, func(e *Entry) error {
		e.Phase = phase.String()
		if commitSHA != "" {
			e.CommitSHA = commitSHA
		}
		return nil
	})
}

// Finish stores the result. It is sent until the Control Plane acknowledges it.
// The first result of a job stands.
func (j *Journal) Finish(result *agentv1.JobResult) error {
	if result.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_UNSPECIFIED {
		return errors.New("a result needs an outcome")
	}
	data, err := protojson.Marshal(result)
	if err != nil {
		return fmt.Errorf("encode result: %w", err)
	}
	return j.update(result.GetJobId(), func(e *Entry) error {
		if e.Result == nil {
			e.Result = data
		}
		return nil
	})
}

// Ack records that the Control Plane has the result. An unknown or unfinished
// job is left as it is.
func (j *Journal) Ack(id string) error {
	err := j.update(id, func(e *Entry) error {
		if e.Result != nil && e.AcknowledgedAt.IsZero() {
			e.AcknowledgedAt = j.now().UTC()
		}
		return nil
	})
	if errors.Is(err, ErrUnknownJob) {
		return nil
	}
	return err
}

// Inventory lists unfinished jobs and finished ones not yet acknowledged, for
// Hello. Entries that cannot be read are named in the error and left out.
func (j *Journal) Inventory() ([]*agentv1.JobState, error) {
	entries, err := j.entries()
	var states []*agentv1.JobState
	for _, e := range entries {
		if !e.AcknowledgedAt.IsZero() {
			continue
		}
		state := &agentv1.JobState{JobId: e.JobID}
		if e.Result != nil {
			result, derr := decode(e)
			if derr != nil {
				err = errors.Join(err, derr)
				continue
			}
			state.Outcome = result.GetOutcome()
		}
		states = append(states, state)
	}
	return states, err
}

// UnackedResults lists the results to send again, oldest job first.
func (j *Journal) UnackedResults() ([]*agentv1.JobResult, error) {
	entries, err := j.entries()
	var results []*agentv1.JobResult
	for _, e := range entries {
		if e.Result == nil || !e.AcknowledgedAt.IsZero() {
			continue
		}
		result, derr := decode(e)
		if derr != nil {
			err = errors.Join(err, derr)
			continue
		}
		results = append(results, result)
	}
	return results, err
}

// Prune removes jobs acknowledged longer ago than Retention.
func (j *Journal) Prune() error {
	entries, err := j.entries()
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, e := range entries {
		if e.AcknowledgedAt.IsZero() || j.now().Sub(e.AcknowledgedAt) < Retention {
			continue
		}
		err = errors.Join(err, atomicfile.Remove(j.path(e.JobID)))
	}
	return err
}

func decode(e Entry) (*agentv1.JobResult, error) {
	result := &agentv1.JobResult{}
	// A newer agent may have written fields this one does not know.
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(e.Result, result); err != nil {
		return nil, fmt.Errorf("job %s: result: %w", e.JobID, err)
	}
	if result.GetJobId() != e.JobID || result.GetOutcome() == agentv1.JobOutcome_JOB_OUTCOME_UNSPECIFIED {
		return nil, fmt.Errorf("job %s: the result is damaged", e.JobID)
	}
	return result, nil
}

// entries reads the whole journal, oldest first.
func (j *Journal) entries() ([]Entry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	files, err := os.ReadDir(j.dir)
	if err != nil {
		return nil, fmt.Errorf("read job journal: %w", err)
	}
	var entries []Entry
	var errs []error
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || !jobID.MatchString(id) {
			continue
		}
		e, err := j.read(id)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		entries = append(entries, e)
	}
	slices.SortFunc(entries, func(a, b Entry) int { return a.AcceptedAt.Compare(b.AcceptedAt) })
	return entries, errors.Join(errs...)
}

func (j *Journal) path(id string) string { return filepath.Join(j.dir, id+".json") }

func (j *Journal) read(id string) (Entry, error) {
	data, err := os.ReadFile(j.path(id))
	if errors.Is(err, fs.ErrNotExist) {
		return Entry{}, ErrUnknownJob
	}
	if err != nil {
		return Entry{}, fmt.Errorf("job %s: %w", id, err)
	}
	var e Entry
	if err := json.Unmarshal(data, &e); err != nil {
		return Entry{}, fmt.Errorf("job %s: %w", id, err)
	}
	if e.JobID != id {
		return Entry{}, fmt.Errorf("job %s: the file names job %q", id, e.JobID)
	}
	return e, nil
}

func (j *Journal) write(e Entry) error {
	data, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("job %s: %w", e.JobID, err)
	}
	if err := atomicfile.Write(j.path(e.JobID), data, 0o600); err != nil {
		return fmt.Errorf("job %s: %w", e.JobID, err)
	}
	return nil
}

func (j *Journal) update(id string, change func(*Entry) error) error {
	if !jobID.MatchString(id) {
		return fmt.Errorf("invalid job ID %q", id)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	e, err := j.read(id)
	if err != nil {
		return err
	}
	if err := change(&e); err != nil {
		return err
	}
	return j.write(e)
}
