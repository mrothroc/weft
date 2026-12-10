package e2eutil

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// StartWorkerForRetention keeps the retained allocations in the test's temp
// tree and exposes the worker stderr and process-group stop barrier.
func (e *LocalWorkerEnv) StartWorkerForRetention(t *testing.T) (string, func()) {
	t.Helper()
	return AFStartWorkerWithBinary(t, HeadBinary(t, "tmpdir retention"), e.Root,
		BuildTestEnv(e.Home, e.DBPath, "PATH="+e.PathEnv, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO",
			"E2E_ENGINE_EXEC_LOG="+e.ExecLog, "E2E_ENGINE_SLEEP_SECS="+e.SleepValue))
}

// AssertTmpdirRunRetained waits for the worker to return from finalization,
// stops it before lease expiry, and checks the checkout and durable outcome.
func AssertTmpdirRunRetained(t *testing.T, db *sql.DB, projectRoot, taskID, stderr string, stop func(), deliverables ...string) {
	t.Helper()
	t.Cleanup(func() {
		if t.Failed() {
			AFLogWorkerStderr(t, stderr)
		}
	})
	const cause = "tmpdir workspace contains uncovered changes"
	var workspace string
	WorkerConcurrencyWait(t, "tmpdir recovery did not reach the worker outcome boundary for task "+taskID, func() bool {
		raw, err := os.ReadFile(stderr)
		if err != nil {
			t.Fatal(err)
		}
		returned := false
		for _, line := range strings.Split(string(raw), "\n") {
			if !strings.Contains(line, cause) {
				continue
			}
			if strings.Contains(line, "runtime error") && strings.Contains(line, " task_id="+taskID+" ") {
				returned = true
			}
			if !strings.Contains(line, "workspace result recovery required") {
				continue
			}
			_, fields, ok := strings.Cut(line, " workspace=")
			candidate, _, hasError := strings.Cut(fields, " error=")
			if !ok || !hasError {
				continue
			}
			if strings.HasPrefix(candidate, `"`) {
				candidate, err = strconv.Unquote(candidate)
				if err != nil {
					t.Fatalf("invalid workspace field in %q: %v", line, err)
				}
			}
			// The pool worker allocates exactly where acquisition recorded.
			var recorded sql.NullString
			if err := db.QueryRow(`SELECT external_effect_recovery_runtime_locator FROM task_queue WHERE task_id=?`, taskID).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if filepath.IsAbs(candidate) && filepath.Base(candidate) == "checkout" && recorded.Valid &&
				strings.HasPrefix(filepath.Base(recorded.String), "weft-ws-") && filepath.Dir(candidate) == recorded.String {
				workspace = candidate
			}
		}
		return returned && workspace != ""
	})
	stop()

	info, err := os.Stat(workspace)
	if err != nil || !info.IsDir() {
		t.Fatalf("tmpdir workspace was not retained: %q: %v", workspace, err)
	}
	for _, relative := range deliverables {
		if _, err := os.Stat(filepath.Join(workspace, relative)); err != nil {
			t.Errorf("retained workspace %q is missing deliverable %q: %v", workspace, relative, err)
		}
	}
	var queueStatus, taskStatus, recoveryState string
	var owner, terminalAt, completedAt, recoveryReason sql.NullString
	if err := db.QueryRow(`SELECT status, leased_by, terminal_at, external_effect_recovery_state,
		external_effect_recovery_reason FROM task_queue WHERE task_id=?`, taskID).Scan(
		&queueStatus, &owner, &terminalAt, &recoveryState, &recoveryReason); err != nil {
		t.Fatal(err)
	}
	if queueStatus != "leased" || owner.String == "" || terminalAt.Valid {
		t.Errorf("retained task %s has terminal or lost queue lease: status=%q owner=%q terminal_at=%v", taskID, queueStatus, owner.String, terminalAt)
	}
	if recoveryState != "held" || recoveryReason.String != "tmpdir_uncovered_changes" {
		t.Errorf("retained task %s has no durable tmpdir recovery hold: state=%q reason=%q", taskID, recoveryState, recoveryReason.String)
	}
	if err := db.QueryRow("SELECT status, completed_at FROM tasks WHERE id=?", taskID).Scan(&taskStatus, &completedAt); err != nil {
		t.Fatal(err)
	}
	if completedAt.Valid || taskStatus == "completed" || taskStatus == "blocked" || taskStatus == "escalated" || taskStatus == "cancelled" {
		t.Errorf("retained task %s reached a terminal outcome: status=%q completed_at=%v", taskID, taskStatus, completedAt)
	}
	count, err := AFEscalationCount(filepath.Join(projectRoot, ".weft", "daemon.db"), taskID)
	if err != nil || count != 0 {
		t.Errorf("retained task %s has escalations: count=%d err=%v", taskID, count, err)
	}
	t.Logf("tmpdir recovery: task=%s workspace=%s task_status=%s queue_status=%s", taskID, workspace, taskStatus, queueStatus)
}
