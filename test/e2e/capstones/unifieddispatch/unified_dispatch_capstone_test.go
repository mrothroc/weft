//go:build darwin || linux

package unifieddispatch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestUnifiedDispatchCapstone proves one workflow path across pool, scheduler-origin,
// and ad hoc placement. The selected shipped binary proves AC (1), (2), and (5)
// and failure paths (a), (b), and (c). Composed in-process native runs of the same
// placements prove AC (3) at terminal-envelope and TaskSource Complete-call
// boundaries and AC (4) from strict REQUIRED-event receive order in a full capture.
// Diagnostics retain receive order and are checked separately through retirement,
// with none after seal. Full-stream order tightens when the separate runtime fix lands.
// Duplicates internal to taskcoord.Reporter are outside this capstone;
// RunFinalizer ownership is unit-guarded. Scheduler crash expiry is held until
// audited operator release, then the same queue row is acquired once. A real
// TERM-resistant engine is killed after timeout with retained typed evidence.
func TestUnifiedDispatchCapstone(t *testing.T) {
	t.Run("recorder_retirement_controls", retirementControl)
	binaries := buildTools(t)
	for _, placement := range []string{"pool", "scheduler", "adhoc"} {
		t.Run("same_workflow/"+placement, func(t *testing.T) { shippedWorkflow(t, binaries, placement) })
	}
	for _, placement := range []string{"pool", "scheduler"} {
		t.Run("composed/"+placement, func(t *testing.T) { composedPool(t, binaries, placement) })
	}

	t.Run("native_short_lease_crashes", func(t *testing.T) {
		native := e2eutil.BuildNativeShortLeaseProvider(t)
		t.Run("pool_survivor_expiry", func(t *testing.T) { poolCrash(t, binaries, native) })
		t.Run("live_holder_expiry", func(t *testing.T) { liveExpiry(t, binaries, native) })
		t.Run("scheduler_worker_hard_kill", func(t *testing.T) { schedulerCrashPrefix(t, binaries, native) })
		t.Run("scheduler_hold_release", func(t *testing.T) { schedulerHoldRelease(t, binaries, native) })
		t.Run("wedged_engine_timeout", func(t *testing.T) { wedgedEngineTimeout(t, binaries, native) })
	})
	t.Run("pool_continuity", poolContinuity)
	t.Run("stock_corridor_range", stockCorridor)
	t.Run("adhoc_sigint", func(t *testing.T) { shippedSIGINT(t, binaries) })
	t.Run("composed/adhoc", func(t *testing.T) { composedAdhoc(t, binaries) })

}

func shippedWorkflow(t *testing.T, binaries tools, placement string) {
	f := newFixture(t, binaries, "30s")
	before := f.receiveBaseline()
	t.Cleanup(func() { f.assertRemote(before) })
	if placement == "adhoc" {
		task := f.task("unified ad hoc")
		run := f.start("tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--model", "fixture-model", "--root", f.pub.Env.Root)
		f.engineOutcome = run
		for range 4 {
			f.release(f.next())
		}
		out, stderr, code := run.wait(t)
		if code != 0 || strings.Count(out, "outcome=completed") != 1 {
			t.Fatalf("ad hoc exit=%d\n%s\n%s", code, out, stderr)
		}
		observations := f.barrier.Snapshot()
		if len(observations) != 4 {
			t.Fatalf("engine entries=%d, want 4", len(observations))
		}
		branch := observations[0].Branch
		if !strings.Contains(out, branch) {
			t.Fatalf("CLI result did not name actual engine branch %q:\n%s", branch, out)
		}
		f.assertGates(task)
		f.assertBranch(branch, observations)
		f.assertRemote(before)
		return
	}

	epoch := e2eutil.StartWorkerConcurrencyEpoch(t, e2eutil.PublicationBinary(), f.pub.Env, placement, false, f.pub.ChildEnv...)
	tasks := []string{f.task("unified first")}
	var scheduler *commandRun
	if placement == "pool" {
		tasks = append(tasks, f.task("unified concurrent companion"))
		for _, task := range tasks {
			f.dispatch(task, "pool")
		}
	} else {
		release := e2eutil.ToolObject(t, f.pub.Env.MCP.CallTool("releases", map[string]any{"action": "create", "project_id": f.pub.Project, "name": "unified active frontier"}))
		releaseID := e2eutil.StringField(t, release, "id")
		for _, args := range [][]string{
			{"tasks", "update", "--task-id", tasks[0], "--update-fields", fmt.Sprintf(`{"release_id":%q}`, releaseID)},
			{"releases", "update", "--release-id", releaseID, "--status", "in_progress"},
		} {
			if out, err := f.pub.CLI(args...); err != nil {
				t.Fatalf("scheduler scope: %v\n%s", err, out)
			}
		}
		scheduler = f.start("scheduler", "start", "--silent")
		e2eutil.WorkerConcurrencyWait(t, "scheduler did not publish readiness", func() bool {
			select {
			case <-scheduler.done:
				data, _ := os.ReadFile(scheduler.stderr)
				t.Fatalf("scheduler returned before frontier: %v\n%s", scheduler.err, data)
			default:
			}
			_, err := os.Stat(filepath.Join(f.pub.Env.Root, ".weft", "daemon.pid"))
			return err == nil
		})
		e2eutil.WorkerConcurrencyWait(t, "scheduler did not commit transfer", func() bool {
			var count int
			err := f.pub.Env.DB.QueryRow("SELECT COUNT(*) FROM dispatch_lifecycle_receipts r JOIN dispatch_lifecycle_handles h ON h.run_id=r.run_id WHERE h.task_id=? AND h.authority_kind='submission' AND r.authority_kind='submission' AND r.effect_kind='scheduler_transfer'", tasks[0]).Scan(&count)
			if err != nil {
				t.Fatal(err)
			}
			return count == 1
		})
		f.assertSchedulerTransfer(tasks[0])
	}
	first := make([]*e2eutil.EngineObservation, 0, len(tasks))
	for range tasks {
		e := f.next()
		if e.Phase != "entered" || e.State != "working" {
			t.Fatalf("expected simultaneous first-state entry: %+v", e)
		}
		first = append(first, e)
	}
	if len(first) == 2 && (first[0].CWD == first[1].CWD || first[0].Branch == first[1].Branch || first[0].PID == first[1].PID) {
		t.Fatal("two live leases share an execution/workspace/result identity")
	}
	for _, e := range first {
		f.release(e)
	}
	for range 3 * len(tasks) {
		f.release(f.next())
	}
	for _, task := range tasks {
		f.waitCompleted(task)
		f.assertGates(task)
	}
	observations := f.barrier.Snapshot()
	e2eutil.WorkerConcurrencyWait(t, "successful run did not finish workspace cleanup", func() bool {
		for _, e := range first {
			if _, err := os.Stat(e.CWD); !os.IsNotExist(err) {
				return false
			}
		}
		return true
	})
	epoch.Stop()
	if scheduler != nil {
		scheduler.Stop(t)
		f.assertSchedulerOrigin(tasks[0])
	}
	refs := f.resultReferences()
	if len(refs) != len(tasks) {
		t.Fatalf("physical result descriptors=%d want %d", len(refs), len(tasks))
	}
	for _, ref := range refs {
		f.assertBranch(ref.Branch, observations)
		if got := f.pub.Git("rev-parse", "--verify", ref.Branch); got != ref.HeadCommit {
			t.Fatalf("retained result %s=%s want reported %s", ref.Branch, got, ref.HeadCommit)
		}
	}
	f.assertRemote(before)
}
