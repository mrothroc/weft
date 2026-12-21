package recoverytest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

func settledWorkspaceListRow(t *testing.T, source, workspaceID string) workspaceRecoveryEntry {
	t.Helper()
	out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-list"), "--root", source)
	if err != nil {
		t.Fatal(err)
	}
	var list struct{ Entries []workspaceRecoveryEntry }
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("read workspace list: %v\n%s", err, out)
	}
	for _, row := range list.Entries {
		if row.WorkspaceID == workspaceID {
			return row
		}
	}
	t.Fatalf("workspace %s missing from list: %s", workspaceID, out)
	return workspaceRecoveryEntry{}
}

func requireSettledWorkspaceRemoved(t *testing.T, f *recoveryCommandFixture, record executor.WorktreeRecord) {
	t.Helper()
	if _, err := os.Lstat(filepath.Dir(record.RootDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace tree or metadata still exists: %v", err)
	}
	if head := clifixture.WorkspaceGit(t, f.source, "rev-parse", "refs/heads/"+record.Branch); head != record.BaseCommit {
		t.Errorf("retained branch moved: %s, want %s", head, record.BaseCommit)
	}
	var count int
	err := f.settledBindingDB(t).QueryRowContext(t.Context(), `
SELECT count(*)
FROM adhoc_operations workspace JOIN adhoc_operations binding USING(lease_token)
WHERE workspace.lease_token=? AND workspace.state='confirmed' AND binding.state='confirmed'
 AND json_extract(CAST(binding.payload AS TEXT),'$.value.action')='recover_task_binding'
 AND json_extract(CAST(workspace.payload AS TEXT),'$.value.binding_recovery_operation_id')=binding.operation_id
 AND COALESCE(json_extract(CAST(workspace.payload AS TEXT),'$.value.terminal_operation_id'),'')=''`,
		record.LeaseToken).Scan(&count)
	if err != nil || count != 1 {
		t.Errorf("want one confirmed workspace intent with the binding audit recorded separately, got %d: %v", count, err)
	}
}

func TestWorkspaceRecoveryReclaimSettledBinding(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	installRecoveryHoldProvider(t, f.source, "", "", "")
	record, digest := f.workspace(t, "recovery-required-reclaim", "settled-binding")
	row := settledWorkspaceListRow(t, f.source, record.WorkspaceID)
	if row.RecordDigest != digest || row.Disposition != executor.WorktreeRecoveryUnsettled || !row.Reclaimable {
		t.Errorf("settled workspace should be reclaimable: %+v", row)
	}
	if out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), record.WorkspaceID,
		"--root", f.source, "--expected-record", digest, "--discard"); err != nil {
		t.Fatalf("reclaim settled workspace: %v\n%s", err, out)
	}
	requireSettledWorkspaceRemoved(t, f, record)
}

func TestWorkspaceRecoveryDiscardSettledBinding(t *testing.T) {
	f := newRecoveryCommandFixture(t)
	record, digest := f.workspace(t, "recovery-required-discard", "settled-binding")
	flags := []string{record.WorkspaceID, "--root", f.source, "--expected-record", digest, "--reason", "inspection complete"}
	var saved adhoclease.Receipt
	for _, replay := range []bool{false, true} {
		out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), flags...)
		if err != nil {
			t.Fatalf("discard settled workspace (replay=%t): %v\n%s", replay, err, out)
		}
		line, raw, _ := strings.Cut(out, "\n")
		var result adhoclease.WorkspaceDiscardResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatalf("decode discard receipt: %v\n%s", err, out)
		}
		if !result.Discarded || !result.BranchRetained || result.Branch != record.Branch || result.WorkspaceID != record.WorkspaceID ||
			result.Replayed != replay || result.Receipt.OperationID == "" || result.Receipt.RunID != record.RunID ||
			line != "discard operation_id="+result.Receipt.OperationID {
			t.Fatalf("unexpected discard result: %+v", result)
		}
		if replay && result.Receipt != saved {
			t.Fatalf("exact replay changed receipt: %+v, want %+v", result.Receipt, saved)
		}
		saved = result.Receipt
		requireSettledWorkspaceRemoved(t, f, record)
	}
}

func TestWorkspaceRecoverySettledBindingRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, update string
	}{
		{"pending-audit", `UPDATE adhoc_operations SET state='pending',receipt=NULL,confirmed_at=NULL WHERE lease_token=? AND kind='reconcile'`},
		{"uncertain-audit", `UPDATE adhoc_operations SET state='uncertain',receipt=NULL,confirmed_at=NULL WHERE lease_token=? AND kind='reconcile'`},
		{"refused-audit", `UPDATE adhoc_operations SET state='refused',receipt=NULL,confirmed_at=NULL WHERE lease_token=? AND kind='reconcile'`},
		{"no-observation", `DELETE FROM adhoc_operations WHERE lease_token=? AND kind='recovery_observation'`},
		{"unconfirmed-observation", `UPDATE adhoc_operations SET state='refused',receipt=NULL,confirmed_at=NULL WHERE lease_token=? AND kind='recovery_observation'`},
		{"other-execution", `UPDATE adhoc_execution_drains SET execution_id='other-execution' WHERE lease_token=?`},
		{"binding-not-closed", `UPDATE adhoc_task_bindings SET phase='held' WHERE lease_token=?`},
		{"missing-selected-terminal", `UPDATE adhoc_grants SET terminal_operation_id='missing-terminal' WHERE lease_token=?`},
		{"refused-terminal", `INSERT INTO adhoc_operations
			(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at)
			SELECT 'refused-terminal',lease_token,run_id,attempt,generation,'fail',request_digest,payload,'refused',created_at
			FROM adhoc_operations WHERE lease_token=? AND kind='reconcile'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRecoveryCommandFixture(t)
			installRecoveryHoldProvider(t, f.source, "", "", "")
			record, digest := f.workspace(t, "recovery-required-refusal", "settled-binding")
			db := f.settledBindingDB(t)
			mutation, err := db.ExecContext(t.Context(), tc.update, record.LeaseToken)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := mutation.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("refusal fixture changed %d rows: %v", n, err)
			}
			if row := settledWorkspaceListRow(t, f.source, record.WorkspaceID); row.Reclaimable || row.Discardable {
				t.Errorf("workspace with unresolved proof was offered for removal: %+v", row)
			}
			flags := []string{record.WorkspaceID, "--root", f.source, "--expected-record", digest}
			if out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-reclaim"), append(flags, "--discard")...); err == nil {
				t.Errorf("reclaim accepted unresolved proof: %s", out)
			}
			if out, err := callRecoveryCommand(t, recoveryCommand(t, "recovery-discard"), append(flags, "--reason", "inspection complete")...); err == nil {
				t.Errorf("discard accepted unresolved proof: %s", out)
			}
			if _, err := os.Stat(filepath.Join(record.RootDir, "retained-output")); err != nil {
				t.Errorf("refusal did not retain workspace material: %v", err)
			}
		})
	}
}
