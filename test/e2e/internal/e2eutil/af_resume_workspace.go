package e2eutil

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func AFPreservedWorkspace(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		if err := os.RemoveAll(path); err != nil {
			t.Errorf("remove preserved workspace %s: %v", path, err)
		}
	})
	if !AFWorkspaceExists(t, path) {
		t.Fatalf("cleanup removed escalation workspace: %s", path)
	}
}

// AFEscalationRow is one row of the escalation store.
type AFEscalationRow struct{ Question, Metadata, Path string }

// AFWaitEscalations waits for want escalations rows to exist for task.
//
// It takes the daemon.db PATH, not an open handle, and reads through
// OpenCapstoneDBReadOnly: the plugin creates daemon.db lazily on its first
// escalation, so a reader that opened (and therefore created) the file first
// would both hide "not there yet" behind "present but empty" and hold a lock
// against the writer. An absent file and a missing escalations table are both
// treated as not-yet-there and retried on the existing poll interval; no new
// sleeps or longer timeouts are involved.
func AFWaitEscalations(t *testing.T, daemonDBPath, task string, want int) []AFEscalationRow {
	t.Helper()
	return AFWaitEscalationsWithin(t, daemonDBPath, task, want, WorkerTerminalTimeout)
}

// AFWaitEscalationsWithin is AFWaitEscalations with an explicit budget, for
// callers whose escalation is not the terminal event they are waiting on and so
// do not need the full worker-terminal budget.
func AFWaitEscalationsWithin(t *testing.T, daemonDBPath, task string, want int, timeout time.Duration) []AFEscalationRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		found, err := afReadEscalations(daemonDBPath, task)
		if err == nil && len(found) == want {
			return found
		}
		if len(found) > want || time.Now().After(deadline) {
			t.Fatalf("escalation rows=%d, want exactly %d: %v", len(found), want, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// AFEscalationCount performs one read of the escalation count for task against
// daemon.db at daemonDBPath. It shares AFWaitEscalations's read-only opener and
// its "absent store does not exist yet" convention: a store that has not been
// created reports 0 rows rather than an error, so a caller polling for a later
// escalation never has to open (and create) the file itself.
func AFEscalationCount(daemonDBPath, task string) (int, error) {
	rows, err := afReadEscalations(daemonDBPath, task)
	if err != nil {
		return 0, err
	}
	return len(rows), nil
}

// afReadEscalations performs one read attempt against the escalation store. A
// store that does not exist yet, or that exists without the escalations table,
// yields an empty result and a nil error: both mean "no escalation recorded
// yet", and a non-nil error is reserved for a real failure to read.
func afReadEscalations(daemonDBPath, task string) ([]AFEscalationRow, error) {
	if _, err := os.Stat(daemonDBPath); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	db, err := openCapstoneDBReadOnly(daemonDBPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query("SELECT question,metadata_json,worktree_path FROM "+EscalationHistoryTable+" WHERE task_id=? ORDER BY created_at ASC,rowid ASC", task)
	if err != nil {
		if capstoneEscalationWaitRetryable(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var found []AFEscalationRow
	for rows.Next() {
		var row AFEscalationRow
		if err := rows.Scan(&row.Question, &row.Metadata, &row.Path); err != nil {
			return found, err
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		return found, err
	}
	return found, nil
}

func AFLogBudgetEscalation(t *testing.T, row AFEscalationRow, attempts int) {
	t.Helper()
	t.Logf("escalation row:\nquestion=%s\nmetadata_json=%s\nworktree_path=%s", row.Question, row.Metadata, row.Path)
	var metadata map[string]string
	if err := json.Unmarshal([]byte(row.Metadata), &metadata); err != nil {
		t.Fatal(err)
	}
	// The first evaluation is free. Each subsequent evaluation uses one rerun.
	AssertBudgetEscalation(t, row, metadata, "verification", attempts-1)
	if metadata["attempt_count"] != fmt.Sprint(attempts) || metadata["workflow_state"] != "escalated" ||
		!strings.Contains(row.Question, "deliberate negative verdict") {
		t.Fatalf("unexpected verification escalation: %s %s", row.Question, row.Metadata)
	}
	if row.Path == "" || metadata["worktree_path"] != row.Path {
		t.Fatalf("missing/mismatched worktree_path: %+v", row)
	}
}

func AssertBudgetEscalation(t *testing.T, row AFEscalationRow, metadata map[string]string, gate string, reruns int) {
	t.Helper()
	if metadata["reason"] != "BUDGET_EXHAUSTED" || metadata["gate_name"] != gate ||
		!strings.Contains(row.Question, "Revision budget exhausted at "+gate+".") ||
		!strings.Contains(row.Question, fmt.Sprintf("Reruns %d/%d.", reruns, reruns)) {
		t.Fatalf("expected budget exhaustion at %s after %d reruns: %s %s", gate, reruns, row.Question, row.Metadata)
	}
}

func AFWorkspaceExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("stat workspace %s: %v", path, err)
	}
	return err == nil
}

func AFStartWorkerWithBinary(t *testing.T, binary, root string, env []string) (string, func()) {
	t.Helper()
	stderr, stop, _ := AFStartCrashableWorkerWithBinary(t, binary, root, env)
	return stderr, stop
}

// AFStartCrashableWorkerWithBinary is AFStartWorkerWithBinary plus crash, which
// SIGKILLs the worker and every descendant process group at once, with no
// grace and no teardown, as a host crash would, and returns once the worker
// has exited. The stop barrier stays registered for cleanup.
func AFStartCrashableWorkerWithBinary(t *testing.T, binary, root string, env []string) (string, func(), func()) {
	t.Helper()
	// Registered before the stop cleanup below, so LIFO runs the stop first and
	// the worker no longer holds a retained workspace when it is removed.
	RemoveRetainedWorkspaces(t, workerStorePath(root, env))
	// Deliberately NOT exec.CommandContext: its default cancel SIGKILLs only the
	// direct child, so the plugin/engine grandchildren the worker spawns would
	// outlive the stop barrier and keep writing to this root. StartInProcessGroup
	// puts the worker and every descendant it spawns in one process group, and
	// StopProcessGroup stops that group. See af_process_group.go.
	cmd := exec.Command(binary, "worker", "start", "--silent", "--quiet") // #nosec G702 -- test-selected assembled binary in an isolated root.
	cmd.Dir, cmd.Env = root, env

	stderrPath := filepath.Join(root, "worker-stderr.log")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr

	exited, waitErr, err := StartInProcessGroup(cmd)
	if err != nil {
		t.Fatalf("start worker: %v", err)
	}

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() { StopProcessGroup(t, cmd, exited) })
	}
	t.Cleanup(stop)
	crash := func() {
		t.Helper()
		if err := crashProcessTree(cmd.Process.Pid); err != nil {
			t.Fatalf("crash worker %d: %v", cmd.Process.Pid, err)
		}
		<-exited
	}

	// `weft worker start` publishes a runtime-registry entry under
	// $HOME/.weft/runtime/workers (resolved from the supplied environment) once the worker has
	// finished setup and is about to run. Its appearance is the boot signal (the
	// legacy .weft/worker.pid file was retired in favour of this per-worker
	// registry).
	deadline := time.Now().Add(10 * time.Second)
	home := ""
	for _, pair := range env {
		if value, ok := strings.CutPrefix(pair, "HOME="); ok {
			home = value
		}
	}
	if home == "" {
		t.Fatal("worker fixture requires an explicit private HOME")
	}
	workersDir := WorkerRuntime(t, home, env).Workers()
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(workersDir); err == nil {
			for _, ent := range entries {
				if strings.HasSuffix(ent.Name(), ".json") {
					return stderrPath, stop, crash
				}
			}
		}
		select {
		case <-exited:
			t.Fatalf("worker exited before startup: %v\nstderr:\n%s", waitErr(), stderrPath)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for worker runtime registry entry\nstderr:\n%s", stderrPath)
	return stderrPath, stop, crash
}

func AFLogWorkerStderr(t *testing.T, path string) {
	t.Helper()
	stderr, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	t.Logf("worker stderr tail:\n%s", strings.Join(lines, "\n"))
}
