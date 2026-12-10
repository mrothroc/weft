package poolstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

type storedFleetColumns struct {
	id, scope, admission sql.NullString
	revision, epoch      sql.Null[uint64]
}

func readFleetWorker(t *testing.T, s *Store, session WorkerSession) (storedFleetColumns, []byte, int) {
	t.Helper()
	var root, worker, instance, seen, updated string
	var columns storedFleetColumns
	var receipt []byte
	var version int
	err := s.db.QueryRowContext(t.Context(), `SELECT w.project_root,w.worker_id,w.session_instance,w.last_seen,w.updated_at,
		w.enrollment_id,w.enrollment_revision,w.authority_epoch,w.native_scope_id,w.admission,o.receipt,o.envelope_version
		FROM pool_workers w JOIN pool_operations o ON o.run_row=w.row_key AND o.kind='worker-session'
		WHERE w.row_key=? AND o.op_key=?`, session.rowKey(), session.SessionInstance).
		Scan(&root, &worker, &instance, &seen, &updated, &columns.id, &columns.revision, &columns.epoch,
			&columns.scope, &columns.admission, &receipt, &version)
	if err != nil {
		t.Fatal(err)
	}
	if got := (WorkerSession{ProjectRoot: root, WorkerID: worker, SessionInstance: instance}); got != session ||
		seen != timefmt.Format(testTime) || updated != timefmt.Format(testTime) {
		t.Fatalf("stored session = %+v at %q/%q, want %+v at %s", got, seen, updated, session, timefmt.Format(testTime))
	}
	return columns, receipt, version
}

func TestNonFleetRegisterPreservesV1Receipt(t *testing.T) {
	ctx := t.Context()
	s := openPool(t, projectRoot(t), func() time.Time { return testTime })
	reg := testRegistration(s.root, "ordinary-worker", 2)
	reg.Engines = []string{"other", "engine", "other"}
	want := fmt.Sprintf(`{"ProjectRoot":%s,"WorkerID":"ordinary-worker","SessionInstance":"session/ordinary-worker","Target":"local","Engines":["engine","other"],"Capacity":2}`,
		quotePoolRoot(t, s.root))
	registerPoolWorker(t, s, reg)
	for _, step := range []string{"initial registration", "replay"} {
		columns, raw, version := readFleetWorker(t, s, reg.WorkerSession)
		if columns != (storedFleetColumns{}) || version != 1 || string(raw) != want {
			t.Errorf("%s stored fleet columns %+v and v%d receipt %s, want NULL fleet columns and v1 %s", step, columns, version, raw, want)
		}
		if step == "initial registration" {
			reg.Engines = []string{"engine", "other"}
			if err := s.Register(ctx, reg); err != nil {
				t.Fatalf("Register replay: %v", err)
			}
		}
	}
	var rows, receipts int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM pool_workers),
		(SELECT count(*) FROM pool_operations WHERE kind='worker-session')`).Scan(&rows, &receipts); err != nil || rows != 1 || receipts != 1 {
		t.Fatalf("Register replay left %d worker rows and %d receipts, err=%v", rows, receipts, err)
	}
}

func quotePoolRoot(t *testing.T, root string) []byte {
	t.Helper()
	raw, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDrainingSettlementUsesExactGrant(t *testing.T) {
	ctx := t.Context()
	s, _, old := fleetEnrollmentFixture(t)
	next := old
	next.SessionInstance = "successor-session"
	seedFleetWorker(t, s, old, "open")
	seedFleetWorker(t, s, next, "open")
	enqueueFleetTestRun(t, s, "own-settlement", old.Engines[0])
	own := mustOffer(t, s, old, "own-poll")
	enqueueFleetTestRun(t, s, "foreign-settlement", next.Engines[0])
	foreign := mustOffer(t, s, next, "foreign-poll")
	ownRef, foreignRef := own.ExecutionRef(s.root), foreign.ExecutionRef(s.root)
	ownOp := OperationRequest{RowKey: own.Run.RowKey, Kind: "test-effect", Key: "effect", Execution: &ownRef}
	foreignOp := OperationRequest{RowKey: foreign.Run.RowKey, Kind: "test-effect", Key: "effect", Execution: &foreignRef}
	for _, op := range []OperationRequest{ownOp, foreignOp} {
		if record, err := s.BeginOperation(ctx, op); err != nil || record.Result.State != OperationPending {
			t.Fatalf("BeginOperation: state=%s err=%v", record.Result.State, err)
		}
	}
	updateFleetFixture(t, s, `UPDATE pool_workers SET admission='draining' WHERE row_key=?`, old.rowKey())
	result := OperationResult{State: OperationApplied, Payload: []byte("applied")}
	forgedRef := foreignRef
	forgedRef.WorkerSession = old.WorkerSession
	forgedOp := foreignOp
	forgedOp.Execution = &forgedRef
	if _, err := s.SettleOperation(ctx, forgedOp, result); !errors.Is(err, ErrConflict) {
		t.Fatalf("draining session settled foreign operation or got wrong refusal: %v, want ErrConflict", err)
	}
	if record, err := s.InspectOperation(ctx, foreignOp); err != nil || record.Result.State != OperationPending {
		t.Fatalf("foreign operation after refused settlement: state=%s err=%v", record.Result.State, err)
	}
	// Clear the foreign effect as its owner so a pending effect cannot mask
	// a missing foreign-session fence in SettleTerminal.
	for _, op := range []OperationRequest{ownOp, foreignOp} {
		if record, err := s.SettleOperation(ctx, op, result); err != nil || record.Result.State != OperationApplied {
			t.Fatalf("owner SettleOperation: state=%s err=%v", record.Result.State, err)
		}
	}
	terminal := TerminalRequest{ExecutionRef: forgedRef, Kind: TerminalComplete, OperationKey: "finish"}
	if _, err := s.SettleTerminal(ctx, terminal); !errors.Is(err, ErrStaleGrant) {
		t.Fatalf("draining session settled foreign terminal grant or got wrong refusal: %v, want ErrStaleGrant", err)
	}
	if got, err := s.GetGrant(ctx, foreign.Grant.RunID, foreign.Grant.Generation); err != nil || got != foreign.Grant {
		t.Fatalf("foreign grant after refused terminal settlement: %+v, %v", got, err)
	}
	terminal.ExecutionRef = ownRef
	if receipt, err := s.SettleTerminal(ctx, terminal); err != nil || receipt.Status != "completed" ||
		receipt.RowKey != own.Run.RowKey || receipt.Generation != own.Grant.Generation || receipt.CapacityHeld {
		t.Fatalf("draining owner SettleTerminal: %+v, %v", receipt, err)
	}
}

func enqueueFleetTestRun(t *testing.T, s *Store, id, engine string) Run {
	t.Helper()
	req := enqueueInput(id)
	req.TaskRef, req.RequiredEngine = id, engine
	run, err := s.BeginAdmission(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run, err = s.PublishAdmission(t.Context(), run.AdmissionRef())
	if err != nil {
		t.Fatal(err)
	}
	return run
}
