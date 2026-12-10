package sqlite

import (
	"strings"
	"testing"
)

func TestSchedulerProducer_CancelReceiptMigration(t *testing.T) {
	s := newTestStore(t)
	// The pre-cancellation ledger is the unmodified v68 declaration; this test
	// reaches the production opener rather than invoking the migration directly.
	if _, err := s.db.Exec("DROP TABLE dispatch_lifecycle_receipts;" + schedulerDispatchExecutionDDL[strings.Index(schedulerDispatchExecutionDDL, "CREATE TABLE dispatch_lifecycle_receipts"):]); err != nil {
		t.Fatal(err)
	}
	cols := pragmaTableColumns(t, s.db, "dispatch_lifecycle_receipts")
	if _, err := s.db.Exec(`INSERT INTO dispatch_lifecycle_receipts(authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at) VALUES('task_execution','ns','task_execution','task',NULL,'acq','acq','progress:effect','progress','effect','digest',7,'binding','request','receipt','ack')`); err != nil {
		t.Fatal(err)
	}
	before := selectColumnValues(t, s.db, "dispatch_lifecycle_receipts", cols)
	if _, err := s.db.Exec("UPDATE _weft_meta SET value='68' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("close reopened store: %v", err)
		}
	}()
	assertColumnTuplesMatch(t, "cancel receipt columns", cols, pragmaTableColumns(t, reopened.db, "dispatch_lifecycle_receipts"))
	assertEveryColumnPreserved(t, "cancel receipt upgrade", reopened.db, "dispatch_lifecycle_receipts", cols, before)
	if _, err = reopened.db.Exec(`INSERT INTO dispatch_lifecycle_receipts(authority_kind,authority_id,authority_scope,operation_key,run_id,acquisition_id,subject_id,effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at) VALUES('task_execution','ns','task_execution','task',NULL,'acq','acq','scheduler_cancel:cancel','scheduler_cancel','cancel','digest',7,'binding','request','receipt','ack')`); err != nil {
		t.Fatalf("source cancellation cannot retain its exact receipt: %v", err)
	}
}
