package recoveryfixture

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func (f *Fixture) SettledBindingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(f.Source, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

// archiveSettledBinding supplies the durable recovery result to the CLI
// fixture. The adhoclease suite exercises the actual settlement writer.
func (f *Fixture) archiveSettledBinding(t *testing.T, g adhoclease.Grant) {
	t.Helper()
	ctx := t.Context()
	binding, err := f.Host.RequestTaskBinding(ctx, g, "provider", "store", "operator")
	if err != nil {
		t.Fatal(err)
	}
	if outcome, code := dispatch.ClassifyOutcome(dispatch.DispatchOutcome{}, &taskcoord.TaskBindingRecoveryError{
		BindingID: binding.ID, Err: adhoclease.ErrBindingDrainUnproven,
	}); outcome != "recovery_required" || code != 7 {
		t.Fatalf("fixture outcome = %s (%d), want recovery_required (7)", outcome, code)
	}
	if err := f.Host.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	authority, err := f.open(ctx, f.Source, f.Layout, runtimepath.CaptureProcess().Paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = authority.Close() })
	db := f.SettledBindingDB(t)
	var epoch string
	var revision uint64
	if err := db.QueryRowContext(ctx, `SELECT epoch,revision FROM adhoc_binding_epochs WHERE binding_id=?`, binding.ID).Scan(&epoch, &revision); err != nil {
		t.Fatal(err)
	}
	req := adhoclease.BindingRecoveryRequest{
		BindingID: binding.ID, Source: f.Source, ExpectedRecord: strings.Repeat("a", 64), Reason: "recover a fenced drain",
	}
	audit, err := adhoclease.NewOperation("reconcile", struct {
		adhoclease.BindingRecoveryRequest
		Action     string   `json:"action"`
		Actor      string   `json:"actor"`
		Epoch      string   `json:"issuer_epoch"`
		Generation string   `json:"generation"`
		Revision   uint64   `json:"binding_revision"`
		Unresolved []string `json:"unresolved_operation_ids"`
	}{req, "recover_task_binding", "uid:" + strconv.Itoa(os.Geteuid()), epoch, g.Run.Lease.Generation, revision, []string{}})
	if err != nil {
		t.Fatal(err)
	}
	audit.ID = authority.BindingRecoveryOperationID(binding.ID)
	const executionID = "fenced-execution"
	now := timefmt.Format(time.Now().UTC())
	observation, err := adhoclease.NewOperation("recovery_observation", adhoclease.RecoveryObservation{
		Proof: "dispatcher_identity", Sequence: 1, AuditID: audit.ID, ObservedAt: now, Recovered: []string{executionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	leader := execproc.ProcessIdentity{PID: 87, Group: 87, Birth: now, Nonce: executionID}
	receipt, err := json.Marshal(execproc.ProcessEvidence{
		Nonce: executionID, Leader: leader, Owned: []execproc.ProcessIdentity{leader}, Joined: true,
		Reason: "process identity uncertain; sampler_fenced=1; sampler_fenced: subscription stopped",
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO adhoc_execution_drains
		(execution_id,lease_token,runner_pid,runner_start_identity,phase,drain_receipt,updated_at)
		VALUES(?,?,?,?, 'unknown',?,?)`, executionID, g.Run.Lease.Token, leader.PID, now, receipt, now); err != nil {
		t.Fatal(err)
	}
	for _, op := range []adhoclease.Operation{audit, observation} {
		raw, err := json.Marshal(f.Host.Receipt(g, op))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO adhoc_operations
			(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,receipt,created_at,confirmed_at)
			VALUES(?,?,?,?,?,?,?,?,'confirmed',?,?,?)`, op.ID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt,
			g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), raw, now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='closed' WHERE binding_id=?`, binding.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=?`, binding.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if recovery, replay, err := authority.BeginBindingRecovery(ctx, req); err != nil || recovery != nil || replay == nil ||
		!replay.Replayed || replay.State != "confirmed" || !replay.GuardAbsent || replay.Receipt.OperationID != audit.ID {
		t.Fatalf("fixture cannot replay the binding recovery: %v, %v, %v", recovery, replay, err)
	}
}
