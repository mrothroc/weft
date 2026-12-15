package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/escalation"
)

type goldenEscalationRows []*escalation.Escalation

func (r goldenEscalationRows) ListPendingEscalations(context.Context) ([]*escalation.Escalation, error) {
	return r, nil
}

// escalationParkEvidence serializes a real ParkEvidence the way the runtime
// does, then asserts the decoder accepts it so a fixture can never drift into
// hand-written JSON that ParseParkEvidence would reject.
func escalationParkEvidence(t *testing.T, runID, placement string) string {
	t.Helper()
	evidence := executor.ParkEvidence{
		Version:          1,
		RunID:            runID,
		Placement:        placement,
		Attempt:          1,
		Generation:       "gen-" + runID,
		ExecutionID:      "exec-" + runID,
		DefinitionSHA256: strings.Repeat("a", 64),
		Mode:             executor.ExecutionLegacy,
		BaseCommit:       strings.Repeat("b", 40),
		CommonSHA256:     strings.Repeat("c", 64),
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatalf("marshal park evidence: %v", err)
	}
	if _, err := executor.ParseParkEvidence(string(raw)); err != nil {
		t.Fatalf("fixture park evidence is not canonical: %v", err)
	}
	return string(raw)
}

func goldenEscalationFixture(t *testing.T) escalation.PendingReport {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	rows := goldenEscalationRows{
		{
			ID:           "esc-adhoc",
			TaskID:       "task-adhoc",
			ExecutorName: "engine-a",
			Question:     "Proceed with adhoc?",
			Options:      []string{"yes", "no"},
			CreatedAt:    time.Date(2026, 12, 15, 9, 55, 0, 0, time.UTC),
			Metadata: map[string]string{
				executor.ParkEvidenceKey: escalationParkEvidence(t, "run-adhoc", "adhoc"),
				"lease_head":             strings.Repeat("d", 40),
			},
		},
		{
			ID:           "esc-pool",
			TaskID:       "task-pool",
			ExecutorName: "engine-b",
			Question:     "Pick a pool option",
			Options:      []string{"alpha", "beta", "gamma"},
			CreatedAt:    time.Date(2026, 12, 15, 11, 30, 0, 0, time.UTC),
			Metadata: map[string]string{
				executor.ParkEvidenceKey: escalationParkEvidence(t, "run-pool", "pool"),
				"lease_head":             strings.Repeat("e", 40),
			},
		},
		{
			ID:        "esc-legacy",
			TaskID:    "task-legacy",
			Question:  "Legacy question",
			CreatedAt: time.Date(2026, 12, 15, 11, 59, 30, 0, time.UTC),
			Metadata:  map[string]string{"engine": "legacy-engine"},
		},
	}
	reader := escalation.NewPendingReader(rows, nil, nil)
	reader.Now = func() time.Time { return now }
	report, err := reader.Read(t.Context())
	if err != nil {
		t.Fatalf("read pending escalations: %v", err)
	}
	return report
}

func readEscalationGolden(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return string(data)
}

// TestWorkerEscalationsGolden pins the pending escalation list's table and
// JSON projections byte for byte against a fixed clock. The fixture rows cover
// an ad hoc parked run, a pool parked run and a legacy row with no park
// evidence, so the new placement/run/parked-head/age fields are all observable.
func TestWorkerEscalationsGolden(t *testing.T) {
	report := goldenEscalationFixture(t)
	for _, tc := range []struct {
		name   string
		format string
		golden string
	}{
		{name: "table", format: "table", golden: "worker_escalations_table.golden"},
		{name: "json", format: "json", golden: "worker_escalations_json.golden"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := newWorkerEscalationsCommand(func(context.Context) (escalation.PendingReport, error) {
				return report, nil
			})
			var out, errOut bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{"--output-format", tc.format})
			if err := cmd.ExecuteContext(t.Context()); err != nil {
				t.Fatalf("execute: %v", err)
			}
			if got, want := out.String(), readEscalationGolden(t, tc.golden); got != want {
				t.Errorf("escalations %s output diverged from golden.\n--- got ---\n%s\n--- want ---\n%s", tc.format, got, want)
			}
		})
	}
}

// TestWorkerEscalationsOutputFormatRejected guards the closed format set.
func TestWorkerEscalationsOutputFormatRejected(t *testing.T) {
	cmd := newWorkerEscalationsCommand(func(context.Context) (escalation.PendingReport, error) {
		return escalation.PendingReport{}, nil
	})
	cmd.SetArgs([]string{"--output-format", "yaml"})
	if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "must be json or table") {
		t.Fatalf("unknown output format accepted: %v", err)
	}
}

// legacyPendingRecord is the exact pre-AC PendingRecord JSON shape. The
// additive compatibility test decodes the new output into it; every existing
// field must survive with its name and value, so new keys may only be added.
type legacyPendingRecord struct {
	ID           string            `json:"id"`
	TaskID       string            `json:"task_id"`
	Title        string            `json:"title,omitempty"`
	ExecutorName string            `json:"executor_name,omitempty"`
	Model        string            `json:"model,omitempty"`
	GateName     string            `json:"gate_name,omitempty"`
	AttemptCount int               `json:"attempt_count,omitempty"`
	Question     string            `json:"question"`
	Options      []string          `json:"options,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
}

type legacyPendingReport struct {
	Count       int                   `json:"count"`
	Escalations []legacyPendingRecord `json:"escalations"`
}

func TestWorkerEscalationsJSONAdditiveCompatibility(t *testing.T) {
	report := goldenEscalationFixture(t)
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	var legacy legacyPendingReport
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("decode into legacy shape: %v", err)
	}
	if legacy.Count != 3 || len(legacy.Escalations) != 3 {
		t.Fatalf("legacy decode lost rows: %+v", legacy)
	}
	got := legacy.Escalations[0]
	if got.ID != "esc-adhoc" || got.TaskID != "task-adhoc" || got.ExecutorName != "engine-a" ||
		got.Question != "Proceed with adhoc?" || !got.CreatedAt.Equal(time.Date(2026, 12, 15, 9, 55, 0, 0, time.UTC)) {
		t.Fatalf("legacy fields changed: %+v", got)
	}
	if !stringSliceEqual(got.Options, []string{"yes", "no"}) {
		t.Fatalf("legacy options changed: %+v", got.Options)
	}
	if got.Metadata[executor.ParkEvidenceKey] == "" || got.Metadata["lease_head"] == "" {
		t.Fatalf("legacy metadata lost park evidence: %+v", got.Metadata)
	}
	// New keys must be present in the new JSON and absent from the legacy struct.
	var envelope struct {
		Escalations []map[string]json.RawMessage `json:"escalations"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatal(err)
	}
	rows := envelope.Escalations
	for _, key := range []string{"run_id", "placement", "parked_head", "age_seconds"} {
		if _, ok := rows[0][key]; !ok {
			t.Errorf("new key %q missing from JSON row: %v", key, rows[0])
		}
	}
}

func stringSliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
