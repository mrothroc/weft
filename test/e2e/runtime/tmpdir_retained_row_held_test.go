//go:build unix

package runtime

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestTmpdirRetainedRowIsHeldNotReacquired pins that a retained tmpdir run's
// queue row survives its lease. Worker A retains the run and stops, so nothing
// renews the lease; the lease is then expired, and the unproven-drain process
// hold that parks the task is released through the audited operator path. A second worker, with its own
// identity, must not re-acquire and re-run the task while the retained work sits in A's
// allocation: the row is durably held and stays listed for the operator.
func TestTmpdirRetainedRowIsHeldNotReacquired(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	declaration := filepath.Join(t.TempDir(), "process.yaml")
	if err := os.WriteFile(declaration, []byte(evidenceFixtureWorkflow+evidenceFixtureCommand), 0600); err != nil {
		t.Fatal(err)
	}
	engine, witness := evidenceFixtureEngine(t, env, fmt.Sprintf("mkdir -p .weft\ncp %q .weft/process.yaml", declaration))
	project := env.CreateProject(t, "retained tmpdir row")
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{"action": "update", "project_id": project, "process_name": "software-engineering"}))
	task := env.CreateTask(t, project, "retain the tmpdir probe", "Write the fixture output.")
	env.EnqueueTaskModel(t, task, engine, "fixture-model")

	stderr, stop := env.StartWorkerForRetention(t)
	e2eutil.AssertTmpdirRunRetained(t, env.DB, env.Root, task, stderr, stop, "probe.txt", ".weft/process.yaml")
	assertEvidenceEngineRan(t, witness, env.Root)
	if t.Failed() {
		return
	}
	before := readRetainedQueueRow(t, env.DB, task)

	// No worker holds the run any more; let its lease run out.
	expired := timefmt.Format(time.Now().Add(-time.Hour))
	if _, err := env.DB.Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", expired, before.id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(witness); err != nil {
		t.Fatal(err)
	}
	// A distinct worker: its own HOME gives it its own identity and runtime
	// registry, so it has no startup claim on worker A's checkpoint.
	_, stopSecond := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "second tmpdir worker"), env.Root,
		e2eutil.BuildTestEnv(t.TempDir(), env.DBPath, "PATH="+env.PathEnv, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO",
			"E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
	defer stopSecond()
	// The expired grant's engine drain is unproven, so the pool first parks the
	// task behind a process-capacity hold. An operator who has verified the
	// engine is gone releases it through the audited path; that must not make
	// the retained row admissible again.
	releaseProcessHold(t, env, task)
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		after := readRetainedQueueRow(t, env.DB, task)
		if after.generation != before.generation || after.attempt != before.attempt || after.owner != before.owner {
			t.Fatalf("second worker re-acquired the retained row: before=%+v after=%+v", before, after)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(witness); err == nil {
		t.Fatal("second worker re-ran the engine for the retained task")
	}
	after := readRetainedQueueRow(t, env.DB, task)
	if after.state != "held" || after.reason != "tmpdir_uncovered_changes" {
		t.Errorf("retained row is not durably held: %+v", after)
	}
	t.Logf("retained row before=%+v after=%+v", before, after)
}

type retainedQueueRow struct {
	id, owner, state, reason string
	generation, attempt      int64
}

func readRetainedQueueRow(t *testing.T, db *sql.DB, task string) retainedQueueRow {
	t.Helper()
	var row retainedQueueRow
	var owner, reason sql.NullString
	var attempt sql.NullInt64
	if err := db.QueryRow(`SELECT id, leased_by, lease_generation, run_attempt, external_effect_recovery_state,
		external_effect_recovery_reason FROM task_queue WHERE task_id=? ORDER BY rowid DESC LIMIT 1`, task).Scan(
		&row.id, &owner, &row.generation, &attempt, &row.state, &reason); err != nil {
		t.Fatal(err)
	}
	row.owner, row.reason, row.attempt = owner.String, reason.String, attempt.Int64
	return row
}

func releaseProcessHold(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) {
	t.Helper()
	var id string
	var revision int64
	deadline := time.Now().Add(15 * time.Second)
	for {
		err := env.DB.QueryRow(`SELECT hold_id, hold_revision FROM worker_process_holds
			WHERE task_id=? AND capacity_state='held'`, task).Scan(&id, &revision)
		if err == nil {
			break
		}
		if !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("expired retained grant never reached a process-capacity hold")
		}
		time.Sleep(50 * time.Millisecond)
	}
	cmd := exec.CommandContext(t.Context(), e2eutil.HeadBinary(t, "release process hold"), "worker", "release-hold", id,
		"--expected-revision", strconv.FormatInt(revision, 10), "--reason", "engine verified stopped; tmpdir run retained", "--json")
	cmd.Dir = env.Root
	cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release-hold %s: %v\n%s", id, err, out)
	}
}
