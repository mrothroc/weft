//go:build darwin || linux

package pluginplacement

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestPluginPlacementCapstone drives a third-party named placement end to end
// through the real CLI: provider discovery, negotiation, admission, workspace
// upload, provider-side execution and the provider-reported terminal line.
func TestPluginPlacementCapstone(t *testing.T) {
	p := newRefProject(t, buildRefPlugin(t))
	const key = "capstone-admission-1"
	task := p.Env.CreateTask(t, p.Project, "reference placement", "Change answer.txt and commit the result.")

	// The engine waits for the release file, so the first dispatch must
	// return while the provider's run is still in flight.
	out, err := p.dispatch(task, key)
	if err != nil {
		t.Fatalf("named dispatch: %v\n%s", err, out)
	}
	// The provider sees the host-derived provider admission key, not the
	// caller's key, so the ledger is read by its one run.
	first, providerKey := p.ledger(t).sole(t)
	runID := first.Accepted.RunAdmission.RunID
	want := "Run " + runID + " completed (reported by weft-local, delivery unverified)"

	t.Run("upload returns before the terminal report exists", func(t *testing.T) {
		if runID == "" || strings.Contains(out, "completed (reported by") || !strings.Contains(out, runID) {
			t.Fatalf("first dispatch must return the accepted run without a terminal line:\n%s", out)
		}
		if first.Uploads != 1 || first.UploadReturnedAt.IsZero() || first.JobPID == 0 || first.Terminal != nil ||
			!first.TerminalAt.IsZero() || len(first.Reports) != 0 || first.TerminalReads < 1 {
			t.Fatalf("upload did not return ahead of an unsettled run: uploads=%d returned=%s pid=%d terminal=%s reports=%v terminal_reads=%d",
				first.Uploads, first.UploadReturnedAt, first.JobPID, first.Terminal, first.Reports, first.TerminalReads)
		}
		db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(p.Env.Root, ".weft", "daemon.db"))
		var rows int
		if err := db.QueryRow(`SELECT count(*) FROM dispatch_placement_terminal_observations`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("host observed a terminal before the run settled: rows=%d err=%v", rows, err)
		}
	})

	p.releaseEngine(t)
	run := p.awaitTerminal(t, providerKey)
	if !run.UploadReturnedAt.Before(run.LaunchedAt) || !run.LaunchedAt.Before(run.TerminalAt) {
		t.Fatalf("provider order: upload returned %s, launched %s, terminal %s", run.UploadReturnedAt, run.LaunchedAt, run.TerminalAt)
	}
	// The host learns the outcome only through placement_terminal_receipt on
	// an exact-key replay.
	out, err = p.dispatch(task, key)
	if err != nil || !strings.Contains(out, want) {
		t.Fatalf("replay after settlement did not print %q: %v\n%s", want, err, out)
	}
	run, _ = p.ledger(t).sole(t)

	t.Run("one matched acquisition and one typed report", func(t *testing.T) {
		if run.Enqueues != 1 || run.Uploads != 1 || run.Launches != 1 || run.RunError != "" {
			t.Fatalf("provider effects: enqueues=%d uploads=%d launches=%d run_error=%q", run.Enqueues, run.Uploads, run.Launches, run.RunError)
		}
		if len(run.Acquisitions) != 1 {
			t.Fatalf("acquisitions=%d, want 1", len(run.Acquisitions))
		}
		// The journal binds the caller's key to the opaque provider key for this run.
		db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(p.Env.Root, ".weft", "daemon.db"))
		var producer, provider string
		if err := db.QueryRow(`SELECT operation_key, provider_admission_key FROM dispatch_admissions WHERE run_id=?`, runID).Scan(&producer, &provider); err != nil {
			t.Fatalf("read admission for run %s: %v", runID, err)
		}
		if producer != key || provider != providerKey || provider == producer || provider == "" {
			t.Fatalf("journal does not bind the dispatch key to the provider key for run %s", runID)
		}
		a := run.Acquisitions[0]
		if a.RunID != runID || a.ProviderAdmissionKey != providerKey || a.Placement != "ref-edge" || a.Attempt != 1 ||
			run.Accepted.AdmissionKey != providerKey || run.Accepted.RunAdmission.Placement != "ref-edge" {
			t.Fatalf("acquisition does not match the accepted admission: %+v accepted=%+v", a, run.Accepted)
		}
		if len(run.Reports) != 1 || run.Reports[0] != "complete:success=true" {
			t.Fatalf("finalizer reports=%v, want exactly one Complete", run.Reports)
		}
		if engineLaunches(p.PublicationFixture) != 1 {
			t.Fatalf("engine launches=%d, want 1", engineLaunches(p.PublicationFixture))
		}
		// The allocation is cleaned after confirmation, so compare paths, not files.
		raw := filepath.Join(p.pluginDir, "state", "workspaces")
		resolved, err := filepath.EvalSymlinks(raw)
		if err != nil {
			t.Fatal(err)
		}
		cwd := p.Observed("cwd")
		if !strings.HasPrefix(cwd, raw+string(filepath.Separator)) && !strings.HasPrefix(cwd, resolved+string(filepath.Separator)) {
			t.Fatalf("engine ran in %q, not in the provider's managed workspace %q", cwd, resolved)
		}
	})

	t.Run("host persists the provider-reported observation", func(t *testing.T) {
		db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(p.Env.Root, ".weft", "daemon.db"))
		var kind, provider, reported string
		var rows int
		if err := db.QueryRow(`SELECT count(*) FROM dispatch_placement_terminal_observations`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT kind, provider_id, reported_result FROM dispatch_placement_terminal_observations WHERE run_id=?`, runID).Scan(&kind, &provider, &reported); err != nil {
			t.Fatalf("no host observation for %s: %v", runID, err)
		}
		if rows != 1 || kind != "complete" || provider != "weft-local" || reported != "explicit_empty" {
			t.Fatalf("observation rows=%d kind=%q provider=%q reported=%q", rows, kind, provider, reported)
		}
	})

	t.Run("exact-key replay launches nothing", func(t *testing.T) {
		replay, err := p.dispatch(task, key)
		if err != nil || !strings.Contains(replay, want) {
			t.Fatalf("replay: %v\n%s", err, replay)
		}
		again, againKey := p.ledger(t).sole(t)
		if againKey != providerKey || again.Uploads != 1 || again.Launches != 1 || len(again.Acquisitions) != 1 || len(again.Reports) != 1 ||
			engineLaunches(p.PublicationFixture) != 1 {
			t.Fatalf("replay repeated effects: uploads=%d launches=%d acquisitions=%d reports=%d engine=%d",
				again.Uploads, again.Launches, len(again.Acquisitions), len(again.Reports), engineLaunches(p.PublicationFixture))
		}
	})

	t.Run("disabled provider refuses before any effect", func(t *testing.T) {
		p.setPlacementEnabled(t, false)
		other := p.Env.CreateTask(t, p.Project, "disabled placement", "Must not run.")
		before := p.effects(t, other)
		out, err := p.dispatch(other, "capstone-admission-disabled")
		if err == nil || !strings.Contains(out+err.Error(), "PLACEMENT_PROVIDER_DISABLED") {
			t.Fatalf("want PLACEMENT_PROVIDER_DISABLED, got err=%v\n%s", err, out)
		}
		// No task, workspace, queue, admission or execution effect.
		if after := p.effects(t, other); after != before {
			t.Fatalf("disabled provider took effects:\nbefore %+v\nafter  %+v", before, after)
		}
	})

	t.Run("detached job never outlives the test", func(t *testing.T) {
		// Leave a job blocked in its engine, as a failing test would.
		p.setPlacementEnabled(t, true)
		if err := os.Remove(filepath.Join(p.Observation, "release")); err != nil {
			t.Fatal(err)
		}
		held := p.Env.CreateTask(t, p.Project, "held placement", "Held until the test ends.")
		if out, err := p.dispatch(held, "capstone-admission-held"); err != nil {
			t.Fatalf("held dispatch: %v\n%s", err, out)
		}
		deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
		for engineLaunches(p.PublicationFixture) < 2 {
			if time.Now().After(deadline) {
				t.Fatal("held job never reached its engine")
			}
			time.Sleep(50 * time.Millisecond)
		}
		var pid int
		for _, run := range p.ledger(t).Runs {
			if run.Terminal == nil && run.JobPID > 0 {
				pid = run.JobPID
			}
		}
		if members := p.sessionMembers(t, pid); pid == 0 || len(members) < 2 {
			t.Fatalf("held job %d should be alive with its engine in its session: %v", pid, members)
		}
		p.reapJobs(t)
		if members := p.sessionMembers(t, pid); len(members) != 0 {
			t.Fatalf("job session %d survived reaping: %v", pid, members)
		}
		gone := time.Now().Add(5 * time.Second)
		// The job's parent plugin has exited, so init reaps it: ESRCH, not a zombie.
		for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			if time.Now().After(gone) {
				t.Fatalf("job pid %d still exists after reaping", pid)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
}

// TestBuiltinPlacementsCapstone runs the built-in pool and ad hoc placements in
// a separate project on the stock bundled weft-local, in the same test binary,
// so the named-placement fixture cannot stand in for production composition.
func TestBuiltinPlacementsCapstone(t *testing.T) {
	f := e2eutil.NewPublicationWorkspace(t, false, e2eutil.PublicationBaseWorkflow, "")
	countingEngine(t, f, false)
	if entries, err := filepath.Glob(filepath.Join(f.Env.Home, ".weft", "plugins", "*")); err != nil || len(entries) != 0 {
		t.Fatalf("stock project must have no user-installed plugin: %v %v", entries, err)
	}

	t.Run("adhoc", func(t *testing.T) {
		task := f.Env.CreateTask(t, f.Project, "stock ad hoc", "Change answer.txt and commit the result.")
		out, err := f.CLI("tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--root", f.Env.Root)
		if err != nil || !strings.Contains(string(out), "outcome=completed exit_code=0") {
			t.Fatalf("ad hoc dispatch: %v\n%s", err, out)
		}
		if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
			t.Fatal("ad hoc result branch was not retained")
		}
		if engineLaunches(f) != 1 {
			t.Fatalf("engine launches=%d, want 1", engineLaunches(f))
		}
	})

	t.Run("pool", func(t *testing.T) {
		f.Dispatch()
		f.WaitSettled()
		status := e2eutil.StringField(t, f.TaskObject(), "status")
		if status != "delivered" && status != "completed" {
			t.Fatalf("pool task settled as %q", status)
		}
		if f.Git("rev-parse", f.Observed("branch")) != f.Observed("head") {
			t.Fatal("pool result branch was not retained")
		}
		if engineLaunches(f) != 2 {
			t.Fatalf("engine launches=%d, want 2", engineLaunches(f))
		}
	})
}
