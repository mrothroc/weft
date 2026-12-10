//go:build unix

package runtime

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestTmpdirCrashedRowIsHeldNotReacquired pins that a tmpdir run whose worker
// dies mid-gate, and never comes back, keeps its queue row out of admission.
// Worker A writes its work and is killed inside the verification gate, so it
// sends no terminal report and no recovery hold. Once the lease expires and
// any unproven-drain process hold is released through the audited operator
// path, a second worker must not re-acquire and re-run the task while the
// retained work sits in A's allocation. The coordinator holds the row in the
// same shape a live worker's hold writes, naming the allocation it recorded
// at acquisition, and the operator listing shows it.
func TestTmpdirCrashedRowIsHeldNotReacquired(t *testing.T) {
	env := e2eutil.NewLocalWorkerEnv(t, 10*time.Millisecond)
	control := t.TempDir()
	started, release := filepath.Join(control, "gate-started"), filepath.Join(control, "gate-release")
	blocking := fmt.Sprintf("\nverification:\n  commands: [[/bin/sh, -c, \"touch %s; while [ ! -e %s ]; do sleep 0.1; done\"]]\n", started, release)
	declaration := filepath.Join(t.TempDir(), "process.yaml")
	if err := os.WriteFile(declaration, []byte(evidenceFixtureWorkflow+blocking), 0600); err != nil {
		t.Fatal(err)
	}
	engine, witness := evidenceFixtureEngine(t, env, fmt.Sprintf("mkdir -p .weft\ncp %q .weft/process.yaml", declaration))
	project := env.CreateProject(t, "crashed tmpdir run")
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{"action": "update", "project_id": project, "process_name": "software-engineering"}))
	task := env.CreateTask(t, project, "retain the crashed tmpdir probe", "Write the fixture output.")
	env.EnqueueTaskModel(t, task, engine, "fixture-model")

	workerA := e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO",
		"E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue)
	stderr, _, crash := e2eutil.AFStartCrashableWorkerWithBinary(t, e2eutil.HeadBinary(t, "crashing tmpdir worker"), env.Root, workerA)
	e2eutil.WorkerConcurrencyWait(t, "worker A never entered the verification gate", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	assertEvidenceEngineRan(t, witness, env.Root)
	checkout, err := os.ReadFile(witness)
	if err != nil {
		t.Fatal(err)
	}
	physicalCheckout := strings.TrimSpace(string(checkout))
	crash()
	crashLog, _ := os.ReadFile(stderr)
	t.Cleanup(func() {
		if t.Failed() {
			logTail(t, "worker A before the crash", crashLog)
		}
	})
	// Let any gate process that outlived the crash finish on its own.
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	crashed := readRetainedQueueRow(t, env.DB, task)
	if crashed.owner == "" || crashed.state != "out_of_scope" {
		t.Fatalf("crashed run is not still leased under its original grant: %+v", crashed)
	}

	// No worker holds the run any more; let its lease run out.
	expired := timefmt.Format(time.Now().Add(-time.Hour))
	if _, err := env.DB.Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", expired, crashed.id); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(witness); err != nil {
		t.Fatal(err)
	}
	secondErr, stopSecond := e2eutil.AFStartWorkerWithBinary(t, e2eutil.HeadBinary(t, "second tmpdir worker"), env.Root,
		e2eutil.BuildTestEnv(t.TempDir(), env.DBPath, "PATH="+env.PathEnv, "TMPDIR="+t.TempDir(), "WEFT_LOG_LEVEL=INFO",
			"E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue))
	defer stopSecond()
	t.Cleanup(func() {
		if t.Failed() {
			raw, _ := os.ReadFile(secondErr)
			logTail(t, "second worker", raw)
		}
	})
	releaseResumeProcessHold(t, env, task)
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		after := readRetainedQueueRow(t, env.DB, task)
		if after.attempt != crashed.attempt || after.owner != crashed.owner {
			t.Fatalf("second worker re-acquired the crashed row: crashed=%+v after=%+v", crashed, after)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := os.Stat(witness); err == nil {
		t.Fatal("second worker re-ran the engine for the crashed task")
	}
	after := readRetainedQueueRow(t, env.DB, task)
	if after.state != "held" || after.reason != "tmpdir_uncovered_changes" || after.generation != crashed.generation+1 {
		t.Fatalf("crashed row is not durably held: crashed=%+v after=%+v", crashed, after)
	}
	allocation := assertRecoveryListHolds(t, env, task, physicalCheckout)
	if _, err := os.Stat(filepath.Join(allocation, "checkout", "probe.txt")); err != nil {
		t.Fatalf("held allocation lost the crashed run's work: %v", err)
	}
	t.Logf("crashed row held: crashed=%+v after=%+v allocation=%s", crashed, after, allocation)
}

// releaseResumeProcessHold releases the task's process-capacity hold through
// the audited operator path when one exists. A row that was never fenced may
// reach no such hold; the second worker's admission is then the observation.
func releaseResumeProcessHold(t *testing.T, env *e2eutil.LocalWorkerEnv, task string) {
	t.Helper()
	var id string
	var revision int64
	deadline := time.Now().Add(10 * time.Second)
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
			t.Log("no process-capacity hold appeared for the task; nothing to release")
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	cmd := exec.CommandContext(t.Context(), e2eutil.HeadBinary(t, "release process hold"), "worker", "release-hold", id,
		"--expected-revision", strconv.FormatInt(revision, 10), "--reason", "engine verified stopped; tmpdir run retained after resume", "--json")
	cmd.Dir = env.Root
	cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("release-hold %s: %v\n%s", id, err, out)
	}
}

// assertRecoveryListHolds checks the operator listing names the held row and
// the allocation the crashed run wrote into.
func assertRecoveryListHolds(t *testing.T, env *e2eutil.LocalWorkerEnv, task, physicalCheckout string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), e2eutil.HeadBinary(t, "recovery list"), "workspace", "recovery-list", "--root", env.Root)
	cmd.Dir = env.Root
	cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("recovery-list: %v\n%s", err, out)
	}
	var list struct {
		HoldScan       string `json:"hold_scan"`
		HeldExecutions []struct {
			TaskID         string `json:"task_id"`
			Reason         string `json:"reason"`
			RuntimeLocator string `json:"runtime_locator"`
		} `json:"held_executions"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatalf("recovery-list output: %v\n%s", err, out)
	}
	for _, held := range list.HeldExecutions {
		if held.TaskID == task && held.Reason == "tmpdir_uncovered_changes" && namesCheckoutAllocation(held.RuntimeLocator, physicalCheckout) {
			return held.RuntimeLocator
		}
	}
	t.Fatalf("recovery-list does not list the held task %s with the allocation of %s: %s", task, physicalCheckout, out)
	return ""
}

// logTail logs the last lines of a worker's captured stderr.
func logTail(t *testing.T, label string, raw []byte) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) > 60 {
		lines = lines[len(lines)-60:]
	}
	t.Logf("%s:\n%s", label, strings.Join(lines, "\n"))
}

// namesCheckoutAllocation reports whether locator is the allocation holding
// the checkout the engine ran in. The engine reports a physical path.
func namesCheckoutAllocation(locator, physicalCheckout string) bool {
	if locator == "" {
		return false
	}
	physical, err := filepath.EvalSymlinks(locator)
	return err == nil && filepath.Join(physical, "checkout") == physicalCheckout
}
