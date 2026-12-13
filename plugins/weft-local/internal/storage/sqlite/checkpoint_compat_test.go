package sqlite

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
)

// TestCheckpoint_LegacyTitleCaseViolationCompat pins the persisted-data
// contract for the gate.Violation = result.Violation canonicalization
// (R3 B1): gate_checkpoints rows written BEFORE the alias stored violation
// entries with TitleCase keys ({"Type","Description","Severity"}) because
// gate.Violation had no JSON tags. After the alias, violations marshal with
// the canonical lowercase tags ({"type","description","severity"}).
//
// The contract this test locks:
//
//  1. Old TitleCase blobs MUST remain readable (encoding/json matches
//     field names case-insensitively, so "Type" populates the field whose
//     tag is "type").
//  2. Re-saving a loaded checkpoint MUST write the canonical lowercase
//     form — the round-trip normalizes legacy rows in place.
//  3. The outer GateResult envelope keys remain TitleCase
//     ("Passed"/"GateName"/"Violations"/"EliminationSet") — GateResult is
//     intentionally NOT aliased; only the nested violation entries change.
func TestCheckpoint_LegacyTitleCaseViolationCompat(t *testing.T) {
	s := newTestStore(t)
	store := NewSQLiteCheckpointStore(s.DB())
	ctx := context.Background()

	const taskID = "task-legacy-titlecase"

	// Seed a row exactly as a pre-alias binary would have written it:
	// TitleCase violation keys inside the passed_gates JSON blob.
	legacyPassedGates := `[{"Passed":false,"GateName":"design_review",` +
		`"Violations":[{"Type":"completeness","Description":"missing section","Severity":"HIGH"}],` +
		`"EliminationSet":false}]`

	_, err := s.DB().ExecContext(ctx,
		`INSERT INTO gate_checkpoints
		 (task_id, lease_token, workspace_path, workspace_uri, passed_gates, stage_output, retry_count, gate_names, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID,
		"lease-legacy",
		"/tmp/ws/legacy",
		"",
		legacyPassedGates,
		`{}`,
		1,
		`["design_review"]`,
		"2026-01-01T00:00:00Z",
		"2026-01-02T00:00:00Z",
	)
	if err != nil {
		t.Fatalf("seed legacy checkpoint row: %v", err)
	}

	// 1. The legacy TitleCase blob must load with all violation fields populated.
	loaded, err := store.LoadCheckpoint(ctx, taskID)
	if err != nil {
		t.Fatalf("LoadCheckpoint(legacy TitleCase blob): %v", err)
	}
	if len(loaded.PassedGates) != 1 {
		t.Fatalf("PassedGates length = %d, want 1", len(loaded.PassedGates))
	}
	gr := loaded.PassedGates[0]
	if gr.GateName != "design_review" || gr.Passed {
		t.Fatalf("GateResult envelope = {Passed:%v GateName:%q}, want {Passed:false GateName:\"design_review\"}", gr.Passed, gr.GateName)
	}
	if len(gr.Violations) != 1 {
		t.Fatalf("Violations length = %d, want 1", len(gr.Violations))
	}
	v := gr.Violations[0]
	if v.Type != "completeness" || v.Description != "missing section" || v.Severity != "HIGH" {
		t.Fatalf("legacy violation did not survive load: %+v", v)
	}

	// 2. Re-saving the loaded checkpoint must write the CANONICAL lowercase
	// violation keys (core/result.Violation JSON tags).
	if err := store.SaveCheckpoint(ctx, *loaded); err != nil {
		t.Fatalf("SaveCheckpoint(loaded legacy): %v", err)
	}

	var rewritten string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT passed_gates FROM gate_checkpoints WHERE task_id = ?`, taskID,
	).Scan(&rewritten); err != nil {
		t.Fatalf("re-read passed_gates: %v", err)
	}

	for _, want := range []string{`"type":"completeness"`, `"description":"missing section"`, `"severity":"HIGH"`} {
		if !strings.Contains(rewritten, want) {
			t.Errorf("re-saved passed_gates missing canonical lowercase key %s\nblob: %s", want, rewritten)
		}
	}
	for _, stale := range []string{`"Type"`, `"Description"`, `"Severity"`} {
		if strings.Contains(rewritten, stale) {
			t.Errorf("re-saved passed_gates still contains legacy TitleCase key %s\nblob: %s", stale, rewritten)
		}
	}

	// 3. The outer GateResult envelope keys stay TitleCase — locked so this
	// task does not silently widen the persisted-format change.
	for _, want := range []string{`"Passed"`, `"GateName"`, `"Violations"`, `"EliminationSet"`} {
		if !strings.Contains(rewritten, want) {
			t.Errorf("re-saved passed_gates missing GateResult envelope key %s\nblob: %s", want, rewritten)
		}
	}

	// 4. Canonical-form round-trip: load the rewritten row again and confirm
	// the violation still populates (forward read of the new format).
	reloaded, err := store.LoadCheckpoint(ctx, taskID)
	if err != nil {
		t.Fatalf("LoadCheckpoint(canonical blob): %v", err)
	}
	rv := reloaded.PassedGates[0].Violations[0]
	if rv.Type != "completeness" || rv.Description != "missing section" || rv.Severity != "HIGH" {
		t.Fatalf("canonical violation did not survive reload: %+v", rv)
	}
}

func TestCheckpointBindingOutputRoundTrip(t *testing.T) {
	store := NewSQLiteCheckpointStore(newTestStore(t).DB())
	raw := json.RawMessage(`{"root":"/ws","task_id":"task","completion_evidence":{"version":2,"evaluated_pass":false,"state":"a","bindings":[{"index":0,"from":"a","to":"b","gate":"probe","options":{"value":1},"input_hash":"fixture"}]}}`)
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: "task", LeaseToken: "lease", WorkspacePath: "/ws", GateNames: []string{"probe"}, StageOutputData: raw})
	if err := store.SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadCheckpoint(t.Context(), "task")
	if err != nil || got == nil || string(got.StageOutput) != string(raw) {
		t.Fatalf("load: %+v %v", got, err)
	}
	list, err := store.ListCheckpoints(t.Context())
	if err != nil || len(list) != 1 || string(list[0].StageOutput) != string(raw) {
		t.Fatalf("list: %+v %v", list, err)
	}
}
