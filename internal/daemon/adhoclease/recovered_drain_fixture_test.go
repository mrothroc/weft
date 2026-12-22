package adhoclease

import (
	"database/sql"
	"os"
	"strconv"
	"testing"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

// SettleFencedDrainForTest creates the persisted result of recovering a joined
// launch whose sampler fenced before proving drain. Supply an empty census
// fixture for the drain proof so the SQL readers don't depend on the host's
// process table. The audit, observation and settlement use the normal writers.
func SettleFencedDrainForTest(t *testing.T, s *Store, g Grant, binding TaskBinding) {
	t.Helper()
	ctx := t.Context()
	drain := legacyTestDrain()
	if _, err := s.exec(ctx, `INSERT INTO adhoc_execution_drains
		(execution_id,lease_token,runner_pid,runner_start_identity,phase,drain_receipt,updated_at)
		VALUES(?,?,?,?,'unknown',?,?)`, drain.execution, g.Run.Lease.Token, drain.runner.PID,
		drain.runner.Birth, fencedReceipt(t, drain.evidence), timefmt.Format(s.now().UTC())); err != nil {
		t.Fatal(err)
	}
	census := recoveryCensus{table: procidentity.IndependentTable{Host: legacyHost}}
	var obs RecoveryObservation
	err := inspectBindingDrains(ctx, s.db, g, census, &obs)
	recovered := obs.Recovered
	if err != nil || len(recovered) != 1 || recovered[0] != drain.execution {
		t.Fatalf("fixture census recovered %v, want %s: %v", recovered, drain.execution, err)
	}
	row, err := s.bindingSnapshot(ctx, s.db, binding.ID, g.SourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	req := BindingRecoveryRequest{BindingID: binding.ID, Source: g.SourceRoot, ExpectedRecord: row.Digest, Reason: "settle the fenced drain"}
	intent := bindingRecoveryIntent{BindingRecoveryRequest: req, Action: bindingRecoveryAction,
		Actor: "uid:" + strconv.Itoa(os.Geteuid()), Epoch: row.Epoch, Generation: row.Generation,
		Revision: row.Revision, Unresolved: row.Unresolved}
	audit, err := NewOperation("reconcile", intent)
	if err != nil {
		t.Fatal(err)
	}
	audit.ID = bindingOperationID(s.authorityID, binding.ID, bindingRecoveryAction)
	if err := s.startBindingAudit(ctx, g, row, audit); err != nil {
		t.Fatal(err)
	}
	observation := RecoveryObservation{Proof: proofDispatcherIdentity, CensusHost: census.table.Host,
		ObservedAt: timefmt.Format(s.now().UTC()), Recovered: recovered}
	if err := s.write(ctx, func(q *sql.Conn) error {
		_, e := s.recordRecoveryObservation(ctx, q, g, binding.ID, audit.ID, observation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	recovery := BindingRecovery{store: s, grant: g, binding: binding, epoch: row.Epoch, audit: audit}
	if err := recovery.AbandonUnissued(ctx); err != nil {
		t.Fatal(err)
	}
	if result, err := recovery.Finish(ctx); err != nil || result.State != "confirmed" || !result.GuardAbsent {
		t.Fatalf("fixture settlement = %+v, want confirmed with guard absent: %v", result, err)
	}
	if err := s.recoveryReady(ctx, g, Operation{}); err != nil {
		t.Fatalf("settled fixture still has recovery holds: %v", err)
	}

	var phase string
	if err := s.db.QueryRowContext(ctx, `SELECT phase FROM adhoc_execution_drains WHERE execution_id=? AND lease_token=?`,
		drain.execution, g.Run.Lease.Token).Scan(&phase); err != nil || phase != "unknown" {
		t.Fatalf("settlement stored drain phase %q, want unknown: %v", phase, err)
	}
}
