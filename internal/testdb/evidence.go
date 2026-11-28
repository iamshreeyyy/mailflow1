package testdb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"mailflow1/internal/mailflow"
)

type Evidence struct {
	Job         mailflow.JobStatus `json:"job"`
	Checkpoints []Checkpoint       `json:"checkpoints,omitempty"`
	Exchanges   []Exchange         `json:"exchanges,omitempty"`
}

type Checkpoint struct {
	Label string             `json:"label"`
	Job   mailflow.JobStatus `json:"job"`
}

type Exchange struct {
	Label        string          `json:"label"`
	Method       string          `json:"method"`
	Path         string          `json:"path"`
	Key          string          `json:"idempotency_key,omitempty"`
	RequestBody  json.RawMessage `json:"request_body,omitempty"`
	Status       int             `json:"status"`
	Location     string          `json:"location,omitempty"`
	ResponseBody json.RawMessage `json:"response_body"`
}

// RecordEvidence exports synthetic integration-test data only when requested.
func RecordEvidence(t *testing.T, name string, evidence Evidence) {
	t.Helper()
	dir := os.Getenv("MAILFLOW_DEMO_EVIDENCE")
	if dir == "" {
		return
	}
	data, err := json.MarshalIndent(evidence, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
