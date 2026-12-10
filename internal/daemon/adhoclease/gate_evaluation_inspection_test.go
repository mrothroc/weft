package adhoclease

import (
	"database/sql"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// TestInspectGateEvaluationsReadsServingProvider seeds two confirmed gate
// audits in operation order and proves run inspect's reader returns each
// record, including the serving plugin id and an explicit empty one.
func TestInspectGateEvaluationsReadsServingProvider(t *testing.T) {
	served, err := NewOperation("gate_evaluation", executor.GateEvaluationRecord{SchemaVersion: 1, Outcome: "passed", GateName: "code_review", Provider: "fixture-review", Attempt: 1})
	if err != nil {
		t.Fatal(err)
	}
	unserved, err := NewOperation("gate_evaluation", executor.GateEvaluationRecord{SchemaVersion: 1, Outcome: "error", GateName: "code_review", Provider: "", Attempt: 2})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := NewOperation("gate_evaluation", executor.GateEvaluationRecord{SchemaVersion: 1, Outcome: "passed", GateName: "ignored", Provider: "ignored", Attempt: 3})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO adhoc_operations VALUES
 ('one','fixture',1,'gate_evaluation','confirmed',?),
 ('two','fixture',2,'gate_evaluation','confirmed',?),
 ('three','fixture',3,'gate_evaluation','pending',?)`, served.Payload, unserved.Payload, pending.Payload); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}

	records, err := InspectGateEvaluations(t.Context(), path, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("gate evaluations=%d, want 2: %+v", len(records), records)
	}
	if records[0].GateName != "code_review" || records[0].Provider != "fixture-review" || records[0].Outcome != "passed" {
		t.Fatalf("served evaluation=%+v", records[0])
	}
	if records[1].Provider != "" || records[1].Outcome != "error" {
		t.Fatalf("unserved evaluation must report an explicit empty provider: %+v", records[1])
	}
}

// TestInspectGateEvaluationsAbsentDatabaseIsEmpty pins the cold read: no
// database and no table both mean no host-recorded evaluations, not an error.
func TestInspectGateEvaluationsAbsentDatabaseIsEmpty(t *testing.T) {
	records, err := InspectGateEvaluations(t.Context(), filepath.Join(t.TempDir(), "missing.db"), "fixture")
	if err != nil || len(records) != 0 {
		t.Fatalf("missing database: records=%v err=%v", records, err)
	}
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE other (id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Error(err)
	}
	records, err = InspectGateEvaluations(t.Context(), path, "fixture")
	if err != nil || len(records) != 0 {
		t.Fatalf("database without adhoc_operations: records=%v err=%v", records, err)
	}
}
