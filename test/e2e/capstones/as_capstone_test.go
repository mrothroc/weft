//go:build unix

package capstones

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestASCapstone is the AS release capstone: it proves, on the integrated tree
// and through the ONE selected binary, that dispatch/lease/worker refusals no
// longer read as success.
//
// # Arms
//
// Each line states what the arm proves and whether the pre-AS merge-base
// binary also fails it (discriminating), passes it (non-discriminating), or
// cannot reach it (sentinel — see as_capstone_sentinels_test.go).
//
//	provider — exactly one storage provider, the bundled weft-local.
//	  Pre-AS control: non-discriminating (a wiring guard, not an AS fix).
//	c_late_status_dispatch_declined/{verified,reviewing} — dispatch at a late
//	  status is declined by name and the status is unchanged. The refusal site
//	  is the PLUGIN's start-state mapping (no_reachable_entry): those states
//	  carry no executor_action and the runner's default continuation reaches a
//	  terminal without work. Pre-AS control: discriminating.
//	a_progress_report_failure/{a1_refused,a2_unavailable} — a refused and an
//	  unavailable report each FAIL the task instead of reading as success, and
//	  the class is carried on the blocked reason. a2 is a genuine progress
//	  report; a1's refused report is the state ack, because on the worker path
//	  the runner acks the entered state before progress and both share one
//	  ownership check, so progress cannot be refused alone there. Pre-AS
//	  control: discriminating (a2 shows the old defect directly: the write
//	  failed and the task still completed).
//	b_approved_design_gate/{b1_design_run_not_refused,
//	  b2_implementation_entry_refused,b2_audited_clear_named} — a design-origin
//	  task runs while the workflow is in design, entering implementation without
//	  an approved design is refused and FAILS the task, and an audited design
//	  clear is named as a handoff that does not satisfy an approved review.
//	  Pre-AS control: discriminating.
//	d_explicit_workflow/{file_collision_preexisting,
//	  no_project_file_divergence_refused,same_name_admitted} — an explicit
//	  --workflow is evaluated against the SAME definition it dispatches. With no
//	  project workflow file, a start state mapped against another process is
//	  refused; the same name is admitted. file_collision_preexisting is pre-AS
//	  (ADR 0009 active-file collision) and explicitly non-discriminating.
//	  Pre-AS control: no_project_file_divergence_refused discriminating;
//	  file_collision_preexisting and same_name_admitted non-discriminating.
//	e_redispatch_start_state — redispatch re-opens an escalated task at the
//	  start state the plugin's mapping derives from the recorded escalation
//	  state, and claims it for the redispatch claimant. Pre-AS control:
//	  non-discriminating (the upstream guard change was test-only).
//	i_scheduler_skips_redispatched — the scheduler leases an ordinary task in
//	  the same release while a redispatched task is never leased by it, read
//	  after the positive. Pre-AS control: non-discriminating (documented
//	  asymmetry).
//	j_plugin_without_workflow_state/{withheld,passthrough_nonvacuity} — a
//	  project-local plugin that withholds worker_workflow_state FAILS the
//	  daemon workflow run before the engine starts, classified UNAVAILABLE, not
//	  REFUSED; the pass-through proxy proves the fixture is not the cause.
//	  Pre-AS control: withheld discriminating; passthrough non-discriminating.
//	h_scheduler_worker_registry_executor — a scheduler Service transfer reaches a
//	  separately running worker. The stock verification gate runs the candidate's
//	  declared artifact check and rejects the fake engine's missing result.
//	  One transfer receipt and one accepted feedback receipt prove ownership.
//	f_scheduler_worker_execution_timeout — the selected run timeout reaches the
//	  worker's blocked engine, which ends with EXECUTION_TIMEOUT. Producer and
//	  worker are both joined on teardown. Historical pre-release discrimination
//	  concerned the removed local hydration path, not this worker composition.
//
// Sentinel (as_capstone_sentinels_test.go) marks the one arm that cannot be
// reached through the binary: g (cancelled terminal request). It names the unit
// test that pins the fix.
//
// Every subprocess runs through the fixture's SELECTED binary; the binary is
// attributed by its linker stamps (`weft --version`), never by vcs.revision.
func TestASCapstone(t *testing.T) {
	if override := os.Getenv("WEFT_CAPSTONE_BINARY"); override != "" && !filepath.IsAbs(override) {
		t.Fatal("WEFT_CAPSTONE_BINARY must be absolute")
	}
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)
	attribution := e2eutil.NewIsolatedEnv(t)
	version := e2eutil.ExecCommand(t, attribution.Root, attribution.Env, 20*time.Second, host.Binary, "--version")
	version.Expect(t, 0)
	t.Logf("linker version: %s; use linker stamps, never vcs.revision", version.Out)

	t.Run("stage_model_received_lease", func(t *testing.T) { asStageModelReceivedLease(t, host.Binary) })
	t.Run("provider", func(t *testing.T) {
		f := newASFixture(t, host.Binary)
		asProvider(t, f)
	})
	t.Run("c_late_status_dispatch_declined", func(t *testing.T) {
		for _, late := range []string{"verified", "reviewing"} {
			t.Run(late, func(t *testing.T) { asLateStatusDeclined(t, host.Binary, late) })
		}
	})
	t.Run("a_progress_report_failure", func(t *testing.T) { asProgressReportFailure(t, host.Binary) })
	t.Run("b_approved_design_gate", func(t *testing.T) { asDesignGatePath(t, host.Binary) })
	t.Run("d_explicit_workflow", func(t *testing.T) {
		t.Run("file_collision_preexisting", func(t *testing.T) { asFileCollisionRefused(t, host.Binary) })
		t.Run("no_project_file_divergence_refused", func(t *testing.T) { asNoFileDivergenceRefused(t, host.Binary) })
		t.Run("same_name_admitted", func(t *testing.T) { asSameWorkflowAdmitted(t, host.Binary) })
	})
	t.Run("e_redispatch_start_state", func(t *testing.T) { asRedispatchStartState(t, host.Binary) })
	t.Run("i_scheduler_skips_redispatched", func(t *testing.T) { asSchedulerSkipsRedispatched(t, host.Binary) })
	t.Run("l_scheduler_only_redispatch_refused", func(t *testing.T) { asSchedulerOnlyRedispatchRefused(t, host.Binary) })
	t.Run("m_scheduler_and_worker_single_dispatch", func(t *testing.T) { asSchedulerAndWorkerDoubleDispatchOnce(t, host.Binary) })
	t.Run("n_clean_shutdown_deregisters", func(t *testing.T) { asCleanShutdownDeregisters(t, host.Binary) })
	t.Run("j_plugin_without_workflow_state", func(t *testing.T) { asPluginWithoutWorkflowState(t, host.Binary) })
	t.Run("h_scheduler_worker_registry_executor", func(t *testing.T) { asSchedulerWorkerRegistryExecutor(t, host.Binary) })
	t.Run("f_scheduler_worker_execution_timeout", func(t *testing.T) { asSchedulerWorkerExecutionTimeout(t, host.Binary) })
	asSentinels(t)
}

// asProvider asserts exactly one storage provider across the fixture root, and
// that it is the bundled weft-local plugin. A pre-AS control also passes this,
// so it is non-discriminating by construction; it is kept so a broken provider
// selection cannot silently invalidate every other arm.
func asProvider(t *testing.T, f *asFixture) {
	t.Helper()
	var providers []struct {
		Name, Source string
		Components   []string
	}
	e2eutil.DecodeJSON(t, f.cli.Run(t, "plugin", "list", "-o", "json").Out, &providers)
	count := 0
	for _, p := range providers {
		for _, c := range p.Components {
			if c == "storage" {
				count++
				if p.Name != "weft-local" || p.Source != "bundled" {
					t.Errorf("wrong storage provider: %+v", p)
				}
			}
		}
	}
	if count != 1 {
		t.Fatalf("storage provider count=%d want=1", count)
	}
}

// asLateStatusDeclined drives a task to a late status through the CLI only,
// then enqueues it through the real daemon dispatch path. The enqueue must be
// REFUSED, naming the status and the decline, the task's status must be
// unchanged, and no task_queue row may exist for it.
func asLateStatusDeclined(t *testing.T, binary, late string) {
	t.Helper()
	f := newASFixture(t, binary)
	_, taskID := f.lateStatusTask(t, late)
	if n := f.queueCount(t, taskID); n != 0 {
		t.Fatalf("instrument: task_queue must be empty before dispatch, got %d", n)
	}
	result := f.enqueue(t, map[string]any{"task_id": taskID})
	if !result.IsError {
		t.Fatalf("dispatch at status %q must be refused; got success result %+v queue=%v", late, result, f.queueProcessNames(t, taskID))
	}
	text := result.Content[0].Text
	t.Logf("REFUSAL TEXT (c/%s): %s", late, text)
	// Boundary: the refusal is a disclosed workflow_start_state decline, it
	// names the late status, and it names why the state is not an entry.
	for _, want := range []string{
		"workflow_start_state declined",
		"WORKFLOW_START_DECLINED",
		`task status "` + late + `"`,
		"is not a usable entry",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal text missing %q; text=%s", want, text)
		}
	}
	if got := f.taskStatus(t, taskID); got != late {
		t.Errorf("refused dispatch changed task status: got %q want %q", got, late)
	}
	if n := f.queueCount(t, taskID); n != 0 {
		t.Errorf("refused dispatch enqueued %d task_queue row(s)", n)
	}
}

// asFileCollisionRefused: with a project workflow file present (a fresh root
// always has one — `weft init` writes .weft/workflows/default.yaml), an explicit
// workflow name that does not match the file is refused by ADR 0009's
// active-file collision check. This check PREDATES AS and is expected to pass
// on the pre-release merge-base too: it is kept as a guard, not as evidence of
// the AS fix.
func asFileCollisionRefused(t *testing.T, binary string) {
	t.Helper()
	f := newASFixture(t, binary)
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, "as foreign-workflow")
	if n := f.queueCount(t, taskID); n != 0 {
		t.Fatalf("instrument: task_queue must be empty before dispatch, got %d", n)
	}
	result := f.enqueue(t, map[string]any{"task_id": taskID, "workflow": "simple-pipeline"})
	if !result.IsError {
		t.Fatalf("foreign workflow must be refused; got success %+v queue=%v", result, f.queueProcessNames(t, taskID))
	}
	text := result.Content[0].Text
	t.Logf("REFUSAL TEXT (d/file_collision_preexisting): %s", text)
	for _, want := range []string{
		`failed to resolve workflow "simple-pipeline"`,
		`requested process "simple-pipeline" conflicts with active workflow file`,
		`(process "software-engineering")`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal text missing %q; text=%s", want, text)
		}
	}
	if n := f.queueCount(t, taskID); n != 0 {
		t.Errorf("refused dispatch enqueued %d task_queue row(s)", n)
	}
}

// asNoFileDivergenceRefused drives the AS agreement check: with NO project
// workflow file, the host resolves the EXPLICITLY requested definition
// (simple-pipeline) while the plugin answers workflow_start_state about the
// task's OWN project process (software-engineering). Before AS that enqueue
// reported `enqueued`; the fix refuses it.
func asNoFileDivergenceRefused(t *testing.T, binary string) {
	t.Helper()
	f := newASFixture(t, binary)
	asRemoveProjectWorkflow(t, f)
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, "as no-file divergence")
	result := f.enqueue(t, map[string]any{"task_id": taskID, "workflow": "simple-pipeline"})
	if !result.IsError {
		t.Fatalf("divergent explicit workflow must be refused with no project file; got success %+v queue=%v", result, f.queueProcessNames(t, taskID))
	}
	text := result.Content[0].Text
	t.Logf("REFUSAL TEXT (d/no_project_file_divergence_refused): %s", text)
	for _, want := range []string{
		`answered about process "software-engineering"`,
		`the host is enqueuing process "simple-pipeline"`,
		"refusing to enqueue a start state derived from another workflow",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("refusal text missing %q; text=%s", want, text)
		}
	}
	if got := f.taskStatus(t, taskID); got != "todo" {
		t.Errorf("refused dispatch changed task status: got %q want %q", got, "todo")
	}
	if n := f.queueCount(t, taskID); n != 0 {
		t.Errorf("refused dispatch enqueued %d task_queue row(s)", n)
	}
}

// asRemoveProjectWorkflow deletes the file-tier workflow (`weft init` writes
// .weft/workflows/default.yaml) BEFORE the MCP session starts, so the host's
// resolver has no active file and must fall back to its embedded+plugin cache.
func asRemoveProjectWorkflow(t *testing.T, f *asFixture) {
	t.Helper()
	dir := filepath.Join(f.cli.Root, ".weft", "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read project workflow dir: %v", err)
	}
	for _, ent := range entries {
		if err := os.Remove(filepath.Join(dir, ent.Name())); err != nil {
			t.Fatalf("remove project workflow %s: %v", ent.Name(), err)
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("project workflow dir not empty: left=%d err=%v", len(left), err)
	}
}

// asSameWorkflowAdmitted is the positive control for (d): the explicit
// workflow's NAME is the one the host and plugin both resolve (with no project
// file), so it is admitted and the queued row's task_spec carries that same
// resolved process.
func asSameWorkflowAdmitted(t *testing.T, binary string) {
	t.Helper()
	f := newASFixture(t, binary)
	asRemoveProjectWorkflow(t, f)
	p := f.cli.Project(t)
	taskID := f.cli.Task(t, p, "as same-workflow")
	// The stock workflow's codex stages run in native sessions, which need a
	// resolved model (ADR 0022 section 4); enqueue refuses one without it.
	result := f.enqueue(t, map[string]any{"task_id": taskID, "workflow": "software-engineering", "model": "gpt-5"})
	if result.IsError {
		t.Fatalf("same-name workflow must be admitted; refused: %s", result.Content[0].Text)
	}
	obj := e2eutil.DecodeObject(t, result.Content[0].Text)
	ahFields(t, obj, map[string]any{"task_id": taskID, "status": "enqueued", "workflow": "software-engineering"})
	names := f.queueProcessNames(t, taskID)
	if len(names) != 1 || names[0] != "software-engineering" {
		t.Fatalf("queued workflow.process_name=%v want [software-engineering]", names)
	}
}
