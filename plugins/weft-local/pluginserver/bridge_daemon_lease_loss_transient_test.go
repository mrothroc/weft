package pluginserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// TestLeaseLostTransientStoreFailureIsClassified pins the loss-report
// classification contract. A definite lease loss is reported through
// handleLeaseLost; when its single transaction loses a real SQLite write
// barrier, the refusal returned to the worker must not be the catch-all
// INTERNAL code. The worker's publishRunLoss retries any refusal
// (core/worker/run_once_loss.go), so a retryable classification is what keeps
// the adapter conformance fixture from treating ordinary store contention as an
// unexpected server fault.
//
// The barrier is real: a second connection holds BEGIN IMMEDIATE while the
// store connection's busy_timeout is zeroed, so the first loss transaction
// fails immediately with SQLITE_BUSY instead of waiting out the production 5s
// budget. Releasing the barrier must let the same loss settle idempotently.
//
// RED at f010214f9: handleLeaseLost wraps every transaction failure as
// workerProtocolError("INTERNAL", ...) (bridge_daemon_lease_loss.go:299), so
// the first refusal is INTERNAL. The protocol has no dedicated retryable
// loss-report code today: RENEWAL_TRANSIENT is renewal-scoped, while CONFLICT
// and REPORT_UNAVAILABLE are the nearest existing semantic codes. This test
// pins only the contract that matters: not the INTERNAL fallback.
func TestLeaseLostTransientStoreFailureIsClassified(t *testing.T) {
	f := newTerminalLockFixture(t, newExecutionMutationAudit())
	f.lock()
	if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1"); err != nil {
		t.Fatal(err)
	}
	// The terminal-lock fixture's task payload carries no work_session_id, so no
	// work session is bound and handleLeaseLost has nothing to revoke. Bind one
	// through the real acquisition path (f.b.bindExecution), the same helper a
	// real grant uses, before the loss, so the retry must revoke it.
	boundSession, err := f.store.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "dispatcher", TaskID: f.taskID, RepoRoot: f.root, ExecutionSource: "test"})
	if err != nil {
		t.Fatal(err)
	}
	lease := executor.TaskLease{
		TaskID:          f.taskID,
		LeaseToken:      f.lease.LeaseToken,
		LeaseGeneration: f.lease.LeaseGeneration,
		Run:             f.lease.Run,
		TaskSpec:        json.RawMessage(fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, boundSession.ID)),
	}
	if err := f.b.bindExecution(t.Context(), &lease, f.lease.LeaseToken, f.lease.LeaseGeneration); err != nil {
		t.Fatal(err)
	}
	binding := redispatchRaceBinding(f.lease)
	params := daemonproto.WorkerLeaseLostParams{
		Loss:         executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: f.taskID, Lease: *binding.Lease, Reason: executor.LeaseLossExpired, ObservedAt: time.Now().UTC()},
		ProcessDrain: &daemonproto.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "loss-transient", NotStarted: true, DrainKnown: true}}},
	}
	raw := redispatchRaceJSON(t, params)

	// A separate connection holds SQLite's writer for the duration of the first
	// attempt. This is the rendezvous: the failure is deterministic because the
	// loss transaction's busy_timeout is zeroed below, never because a sleep.
	contender, err := sql.Open("sqlite", filepath.Join(f.root, "escalate-crash.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = contender.Close() }()
	if _, err := contender.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	var busyTimeout int
	if err := f.store.DB().QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}

	firstErr := func() error {
		_, err := f.b.handleLeaseLost(t.Context(), raw)
		return err
	}()
	if _, err := contender.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), fmt.Sprintf("PRAGMA busy_timeout=%d", busyTimeout)); err != nil {
		t.Fatal(err)
	}

	if firstErr == nil {
		t.Fatal("contended loss transaction was accepted; the busy barrier did not bite")
	}
	var wire *transport.ProtocolError
	if !errors.As(firstErr, &wire) {
		t.Fatalf("first loss attempt returned %T, want *transport.ProtocolError", firstErr)
	}
	if wire.Code == transport.ProtocolCodeInternalFallback {
		t.Fatalf("transient store busy escaped as %q (%s); want a classified retryable refusal, not INTERNAL", wire.Code, wire.Message)
	}

	// The retry, now uncontended, must settle and then replay idempotently.
	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := f.b.handleLeaseLost(t.Context(), raw); err != nil {
			t.Fatalf("loss attempt %d after contention was refused: %v", attempt, err)
		}
	}
	holds, err := f.store.ListProcessHolds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(holds) != 1 || holds[0].ExecutionID != lease.ExecutionID || holds[0].TaskID != f.taskID || holds[0].Lease != *binding.Lease {
		t.Fatalf("retry did not retain exactly one exact process hold: %+v", holds)
	}
	if holds[0].CapacityState != "proven_drained" {
		t.Fatalf("settled hold capacity=%q want proven_drained", holds[0].CapacityState)
	}
	sessions, err := f.store.ListWorkSessions(t.Context(), storage.WorkSessionFilter{TaskID: f.taskID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	settled := false
	for _, session := range sessions {
		if session.Metadata["lease_execution_id"] != lease.ExecutionID {
			continue
		}
		if session.Status != model.WorkSessionStatusRevoked {
			t.Fatalf("settled loss session status=%q want revoked", session.Status)
		}
		settled = true
	}
	if !settled {
		t.Fatalf("no work session captured execution %s", lease.ExecutionID)
	}
}
