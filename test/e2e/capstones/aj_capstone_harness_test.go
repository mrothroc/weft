package capstones

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// ajStartWorkerWithBinary starts `weft worker start` on the given binary in the
// scenario's hermetic root, returning the worker's stderr log path and a stop
// function. It mirrors afStartWorkerWithBinary's contract (which landed at
// 819ef99b and is imported by ah_capstone_helpers_test.go) while guaranteeing
// the worker is the SAME binary as the CLI and MCP session under test.
func ajStartWorkerWithBinary(t *testing.T, binary string, e *e2eutil.LocalWorkerEnv) (string, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, binary, "worker", "start", "--silent", "--quiet") // #nosec G702 -- test-selected assembled binary in an isolated root.
	cmd.Dir = e.Root
	cmd.Env = e2eutil.BuildTestEnv(e.Home, e.DBPath,
		"PATH="+e.PathEnv,
		"E2E_ENGINE_EXEC_LOG="+e.ExecLog,
		"E2E_ENGINE_SLEEP_SECS="+e.SleepValue,
	)

	stderrPath := filepath.Join(e.Root, "worker-stderr.log")
	stderr, err := os.Create(stderrPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stderr.Close() })
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start worker %s: %v", binary, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		})
	}
	t.Cleanup(stop)

	// The runtime-registry entry under .weft/runtime/workers is the boot signal.
	deadline := time.Now().Add(10 * time.Second)
	workersDir := e2eutil.WorkerRuntime(t, e.Home, cmd.Env).Workers()
	for time.Now().Before(deadline) {
		if entries, err := os.ReadDir(workersDir); err == nil {
			for _, ent := range entries {
				if filepath.Ext(ent.Name()) == ".json" {
					return stderrPath, stop
				}
			}
		}
		select {
		case err := <-done:
			t.Fatalf("worker exited before startup: %v\nstderr log: %s", err, stderrPath)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for worker runtime registry entry\nstderr log: %s", stderrPath)
	return stderrPath, stop
}

// ajWriteTier1ProcessYAML writes the project's tier-1 workflow file. This is the
// sanctioned way to establish workflow state: ADR 0004 / test/e2e/AGENTS.md
// forbid injecting it with SQL. The tier-1 file must declare its gates
// (`gates:`), because a non-empty gate body at tier 1 is a hard error.
func ajWriteTier1ProcessYAML(t *testing.T, root, body string) {
	t.Helper()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write tier-1 %s: %v", path, err)
	}
}

// ajEscalationWorkflowYAML is the tier-1 workflow shared by the escalation arms.
//
// The binding names `aj_unserved_gate`, which NO active owner declares, and it
// omits `on_unavailable`, so the DOCUMENTED DEFAULT applies. That is the
// af_bundled_only_gate_runner_test.go shape: no HTTP stub, no review owner, no
// revision-budget tuning, and — critically — no SQL that writes task or
// workflow state.
//
// `gates:` declares the gate, which is what makes the binding statically valid
// (ADR 0003/0004: the gate must resolve against the config's declaration; a
// tier-1 binding may not carry a gate body).
const ajEscalationWorkflowYAML = `
process: {name: aj-escalation}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: in_progress}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
 - {from: checked, to: [in_progress]}
 - {from: in_progress, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: aj_unserved_gate
gates:
  aj_unserved_gate: {}
`

// ajQueueRow is one task_queue row observed read-only.
type ajQueueRow struct {
	id     string
	status string
}

// ajQueueRows reads every task_queue row for the task in rowid order through the
// scenario's shared opener. It fails loudly on an EMPTY set: an assertion that
// "no row is leased" iterated over zero rows observes nothing, which is the
// vacuous-green trap everywhere in this package.
func ajQueueRows(t *testing.T, e *e2eutil.LocalWorkerEnv, task string) []ajQueueRow {
	t.Helper()
	rows, err := e.DB.Query("SELECT id,status FROM task_queue WHERE task_id=? ORDER BY rowid", task)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []ajQueueRow
	for rows.Next() {
		var r ajQueueRow
		if err := rows.Scan(&r.id, &r.status); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatalf("task_queue has NO rows for %s: a leased-row assertion over an empty set passes vacuously", task)
	}
	return out
}

// ajQueueSnapshot renders the queue rows for failure messages.
func ajQueueSnapshot(t *testing.T, e *e2eutil.LocalWorkerEnv, task string) string {
	t.Helper()
	rows, err := e.DB.Query("SELECT id,status FROM task_queue WHERE task_id=? ORDER BY rowid", task)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var statuses []string
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, id+":"+status)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(statuses) == 0 {
		return "(no rows)"
	}
	return strings.Join(statuses, ", ")
}

// ajWaitQueueSettled polls until the task's queue row leaves the transient
// "leased" state, returning the observed rows (deadline-bounded) so the caller
// asserts on a SETTLED state rather than racing the sweep.
//
// Polling is the BARRIER, and it does NOT weaken the assertion: the escalation
// row commits BEFORE the queue sweep does, so a single read can legitimately
// observe the pre-sweep `leased` state. On the merge-base the sweep never runs
// at all, so the row stays `leased` for the whole deadline and the assertion
// still fails there — that is exactly the discriminating behaviour arm 09 needs.
func ajWaitQueueSettled(t *testing.T, e *e2eutil.LocalWorkerEnv, task string, timeout time.Duration) []ajQueueRow {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rows := ajQueueRows(t, e, task)
		leased := false
		for _, r := range rows {
			if r.status == "leased" {
				leased = true
			}
		}
		if !leased || time.Now().After(deadline) {
			return rows
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ajCountGateEvaluationRows counts public audit records across every page.
// The before/after delta proves the resumed execution also recorded its gates.
func ajCountGateEvaluationRows(t *testing.T, h e2eutil.CapstoneHost, env *e2eutil.LocalWorkerEnv, task string) int {
	t.Helper()
	records, err := e2eutil.ReadGateEvaluations(task, func(offset int) ([]byte, error) {
		result := aeCapstoneRun(t, h.Binary, env.Root, "read gate evaluations", 0,
			e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv),
			"tasks", "list_gate_evaluations", "--task-id", task, "--limit", "200", "--offset", fmt.Sprint(offset))
		return []byte(result.stdout), nil
	})
	if err != nil {
		t.Fatalf("count gate evaluations for %s: %v", task, err)
	}
	return len(records)
}

// ajDaemonDBPath is the escalation store the plugin-side worker creates on its
// FIRST escalation. Its absence at MCP boot is the premise arm 10 asserts.
func ajDaemonDBPath(root string) string {
	return filepath.Join(root, ".weft", "daemon.db")
}
