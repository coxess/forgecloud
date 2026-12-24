package connection

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/coxess/forgecloud/internal/agent/atomicfile"
)

// Status is written where the installer can read it, to learn whether a newly
// installed agent has connected.
type Status struct {
	State        State     `json:"state"`
	ServerID     string    `json:"server_id,omitempty"`
	AgentVersion string    `json:"agent_version"`
	ChangedAt    time.Time `json:"changed_at"`
}

// WriteStatus replaces the status file.
func WriteStatus(path string, s Status) error {
	data, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("encode status: %w", err)
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}
