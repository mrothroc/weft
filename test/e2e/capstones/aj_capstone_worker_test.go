package capstones

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// ajArm01DesignScore retains the historical arm name; structural review no longer scores content.
func ajArm01DesignScore(t *testing.T, h e2eutil.CapstoneHost) {
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, h.Binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
	projectID := env.CreateProject(t, "AJ structural review")
	taskID := env.CreateTask(t, projectID, "structural deficiency", "LOCAL_WORKER_SUCCESS")
	args := map[string]any{"action": "store", "task_id": taskID, "agent_id": "aj-design-author", "proposed_solution": "Use existing patterns.", "implementation_plan": "Implement and verify.", "technical_decisions": "Reuse architecture.", "testing_strategy": "Check boundaries.", "risk_assessment": "Check compatibility."}
	if res := e2eutil.ParseToolResult(t, env.MCP.CallTool("designs", args)); res.IsError {
		t.Fatalf("designs store refused: %s", res.Content)
	}
	raw := env.MCP.CallTool("designs", map[string]any{"action": "review", "task_id": taskID})
	if res := e2eutil.ParseToolResult(t, raw); res.IsError {
		t.Fatalf("designs review refused: %s", res.Content)
	}
	obj := e2eutil.ToolObject(t, raw)
	if _, ok := obj["score"]; ok {
		t.Fatal("structural review contains content score")
	}
	if obj["review_scope"] != "structural" || obj["content_evaluated"] != false || obj["approval_required"] != true || obj["disposition"] != "NEEDS_REVISION" {
		t.Fatalf("wrong structural contract: %#v", obj)
	}
	if v, ok := obj["status_transition"]; !ok || v != nil {
		t.Fatalf("expected explicit null transition: %#v", obj)
	}
	findings, ok := obj["findings"].([]any)
	if !ok || len(findings) != 3 {
		t.Fatalf("deficient fixture finding drift: %#v", obj["findings"])
	}
	want := map[string]string{"Completeness": "CRITICAL", "Trade-off Analysis": "MEDIUM", "Actionability": "MEDIUM"}
	for _, raw := range findings {
		f := raw.(map[string]any)
		category := f["category"].(string)
		if f["severity"] != want[category] {
			t.Fatalf("unexpected finding: %#v", f)
		}
		delete(want, category)
	}
	if len(want) != 0 {
		t.Fatalf("missing findings: %v", want)
	}
	reasons := map[string]string{}
	for _, raw := range obj["unevaluated"].([]any) {
		entry := raw.(map[string]any)
		reasons[entry["name"].(string)] = entry["reason"].(string)
	}
	for name, reason := range map[string]string{"Task Alignment": "no gate registered", "Constraint Coverage": "no KB decisions found", "Security": "no security finding"} {
		if reasons[name] != reason {
			t.Fatalf("missing diagnostic limitation: %v", reasons)
		}
	}
}

// ajEscalationEnv builds the hermetic root, the project and the task. It does
// NOT enqueue: arm 10 must observe the daemon.db premise between construction
// and the run, so the two phases are separate.
func ajEscalationEnv(t *testing.T, binary string) (*e2eutil.LocalWorkerEnv, string) {
	t.Helper()
	env := e2eutil.NewLocalWorkerEnvWithBinary(t, binary, 10*time.Millisecond, e2eutil.WorkerConfigYAML())
	projectID := env.CreateProject(t, "AJ escalation scenario")
	taskID := env.CreateTask(t, projectID, "escalate on unserved gate", "LOCAL_WORKER_SUCCESS")
	// Written BEFORE enqueue: dispatch resolves the active workflow through the
	// shared file loader at dispatch time (ADR 0009).
	ajWriteTier1ProcessYAML(t, env.Root, ajEscalationWorkflowYAML)
	return env, taskID
}

// ajEscalateToTerminal enqueues, waits for the task pause and its durable
// daemon escalation, then stops the worker.
//
// The task pause and queue sweep commit in the SDLC store before the outbox
// delivers the escalation to daemon.db. Keep the worker alive through delivery.
func ajEscalateToTerminal(t *testing.T, h e2eutil.CapstoneHost, env *e2eutil.LocalWorkerEnv, taskID string) {
	t.Helper()
	env.EnqueueTask(t, taskID, "codex")
	_, stop := ajStartWorkerWithBinary(t, h.Binary, env)
	env.WaitForTask(t, taskID, func(task e2eutil.DBTask) bool { return task.Status == "escalated" }, e2eutil.WorkerTerminalTimeout)
	row := e2eutil.AFWaitEscalations(t, ajDaemonDBPath(env.Root), taskID, 1)[0]
	stop()

	var metadata map[string]string
	if err := json.Unmarshal([]byte(row.Metadata), &metadata); err != nil {
		t.Fatalf("decode AJ escalation metadata: %v", err)
	}
	audit, err := e2eutil.ReadGateEvaluationsMCP(env.MCP, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit) != 1 || audit[0].GateName != "aj_unserved_gate" || audit[0].Outcome != "unavailable" ||
		audit[0].PolicyAction != "escalate" || audit[0].EvaluationID == "" ||
		metadata["evaluation_id"] != audit[0].EvaluationID ||
		metadata["reason"] != "GATE_UNAVAILABLE" || metadata["gate_name"] != "aj_unserved_gate" {
		t.Fatalf("AJ escalation must come from the unserved gate: metadata=%v audit=%+v", metadata, audit)
	}
}

// ajRunResumedToTerminal runs the worker until the task settles, then stops it,
// returning the status it settled on. It is the resume half of arm 06: the
// redispatch already happened, so all that is needed is to let a worker lease
// the reopened row and run it.
//
// Stopping the worker is the BARRIER, not decoration: audit rows are written by
// the worker, so the count must be read after the worker has exited or the
// assertion races the writes it is measuring.
//
// It does NOT fail when the resumed run does not reach `escalated`. On the
// pre-fix tree that run ends `blocked` because the ownership-gated audit write
// is itself refused — and a fatal here would fire BEFORE arm 06's own boundary,
// which is exactly the confounded control this arm was rewritten to avoid. The
// settled status is returned so the caller can report it alongside the audit
// count that is the real assertion.
func ajRunResumedToTerminal(t *testing.T, h e2eutil.CapstoneHost, env *e2eutil.LocalWorkerEnv, taskID string) string {
	t.Helper()
	stderrPath, stop := ajStartWorkerWithBinary(t, h.Binary, env)
	defer stop()

	settled := map[string]bool{"escalated": true, "blocked": true, "completed": true, "failed": true}
	deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
	var status string
	for {
		status = env.GetTask(t, taskID).Status
		if settled[status] {
			// Re-read once after a short settle so a transient state cannot be
			// mistaken for the settled one.
			time.Sleep(150 * time.Millisecond)
			status = env.GetTask(t, taskID).Status
			return status
		}
		if time.Now().After(deadline) {
			e2eutil.AFLogWorkerStderr(t, stderrPath)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			cmd := exec.CommandContext(ctx, h.Binary, "tasks", "get", "--task-id", taskID)
			cmd.Dir = env.Root
			cmd.Env = e2eutil.BuildTestEnv(env.Root, env.DBPath, "PATH="+env.PathEnv)
			snapshot, err := cmd.CombinedOutput()
			cancel()
			t.Logf("AJ arm06 public tasks get (locked_by/claimed_by): error=%v output=%s", err, snapshot)
			t.Logf("AJ arm06: resumed attempt did not settle within %s (last status %q, task_queue rows=%s)",
				e2eutil.WorkerTerminalTimeout, status, ajQueueSnapshot(t, env, taskID))
			return status
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// ajArm06ResumedRunAudits pins [internal reference].
//
// BOUNDARY: the COUNT of gate_evaluation audit rows for the task, before vs
// after a redispatch+resume. The defect was not that the resumed run failed —
// it COMPLETED while every ownership-gated audit write was refused, so the loss
// was silent (the commit message for 23db11af records "11 ERROR lines and ZERO
// gate_evaluation rows" on the resumed run). Asserting "rows > 0" would pass on
// the FIRST run alone and prove nothing; asserting a nonzero DELTA is the
// assertion that actually observes the resumed run.
//
// The counter-assertion matters just as much: the resumed attempt must be shown
// to have REALLY run (a new queue row and a second terminal escalation), or a
// zero delta could just mean nothing executed.
func ajArm06ResumedRunAudits(t *testing.T, h e2eutil.CapstoneHost) {
	env, taskID := ajEscalationEnv(t, h.Binary)
	ajEscalateToTerminal(t, h, env, taskID)

	// The first run's audits. This is the control against the second run: it is
	// NOT the assertion, so a zero here fails loudly rather than quietly making
	// the delta assertion unsatisfiable.
	before := ajCountGateEvaluationRows(t, h, env, taskID)
	if before == 0 {
		t.Fatalf("AJ arm06 task 1000000000000008: the FIRST (escalating) run recorded no gate_evaluation rows; "+
			"the resume delta cannot be measured. task_queue rows=%s", ajQueueSnapshot(t, env, taskID))
	}
	rowsBefore := ajQueueRows(t, env, taskID)

	// Redispatch on a FRESH MCP session, deliberately NOT env.mcp.
	//
	// env.mcp is the ORIGINAL session, started by newLocalWorkerEnv before
	// .weft/daemon.db existed. On the pre-AJ tree that session is REFUSED by a
	// DIFFERENT AJ defect: the boot-time os.Stat gate fixed by task
	// [internal reference], which is arm 10's defect.
	// Redispatching through it here would make this arm fail on the merge-base
	// for arm 10's reason, never reaching its own boundary — a control that fails
	// before the assertion under test cannot discriminate the fix it claims to
	// pin. Separating task [internal reference] from task [internal reference] is
	// the whole point: a regression in either is then attributable to exactly one
	// arm. Arm 10 keeps the original-session path, because that IS its defect.
	//
	// The fresh session starts after the first escalation created daemon.db, so
	// both tree states can redispatch and the only thing left to differ is the
	// audit delta. It uses h.binary so the ONE-binary rule holds.
	redispatchMCP := e2eutil.StartMCPWithBinary(t, h.Binary, env.DBPath, env.Root,
		"PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue)

	// The engine label is not an owner; the reopened claim is a reservation the
	// leasing worker adopts.
	raw := redispatchMCP.CallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if res := e2eutil.ParseToolResult(t, raw); res.IsError {
		t.Fatalf("AJ arm06 task 1000000000000008: redispatch refused: %s", res.Content)
	}
	if got := e2eutil.ToolObject(t, raw)["status"]; got != "redispatched" {
		t.Fatalf("AJ arm06 task 1000000000000008: redispatch status = %v, want redispatched (%s)", got, raw)
	}

	// Run the resumed attempt to settle. This is the BARRIER, deliberately not
	// fatal: see ajRunResumedToTerminal.
	status := ajRunResumedToTerminal(t, h, env, taskID)

	// (a) The resumed attempt really executed: a second queue row.
	rowsAfter := ajQueueRows(t, env, taskID)
	if len(rowsAfter) <= len(rowsBefore) {
		t.Fatalf("AJ arm06 task 1000000000000008: redispatch created no new queue row (%d -> %d); "+
			"the resumed run did not happen, so a delta assertion would be vacuous. rows=%s",
			len(rowsBefore), len(rowsAfter), ajQueueSnapshot(t, env, taskID))
	}

	// (b) THE BOUNDARY: the resumed run's audits landed. This is the assertion
	//     that must be the line that fires on the pre-fix tree, so it is ordered
	//     before the (informational) settled-status observation below.
	after := ajCountGateEvaluationRows(t, h, env, taskID)
	if after <= before {
		t.Errorf("AJ arm06 task 1000000000000008: gate_evaluation rows %d -> %d across the resumed run "+
			"(resumed run settled %q) — the reopened claim is a reservation and the leasing worker must "+
			"adopt it, or every ownership-gated write is refused (owner mismatch).", before, after, status)
	}

	// (c) Informational: the resumed run's settled status. On the pre-fix tree it
	//     ends `blocked` precisely BECAUSE the audit write was refused; it is
	//     reported so the failure above reads as a chain, not a mystery. This is
	//     not the boundary and is checked after it.
	if status != "escalated" {
		t.Errorf("AJ arm06 task 1000000000000008: resumed run settled %q, want escalated (task_queue rows=%s)",
			status, ajQueueSnapshot(t, env, taskID))
	}
	t.Logf("AJ arm06 task 1000000000000008: gate_evaluation rows %d -> %d across redispatch+resume (settled %q)",
		before, after, status)
}

// ajArm09QueueLeaseReleased pins [internal reference].
//
// BOUNDARY: the STATUS COLUMN of the task_queue row after a workflow escalation,
// read through the shared opener. The row must not be left in the transient
// "leased" state — a lease is a queue-level claim, and an escalation that ends
// the run without sweeping it strands the row forever.
//
// This reads the queue row, NOT the escalations table: the escalated
// disposition legitimately lands in `escalations`, so observing that table says
// nothing about the lease.
func ajArm09QueueLeaseReleased(t *testing.T, h e2eutil.CapstoneHost) {
	env, taskID := ajEscalationEnv(t, h.Binary)
	ajEscalateToTerminal(t, h, env, taskID)

	// The escalation really happened; if it did not, a "not leased" verdict
	// could come from a run that never leased anything.
	e2eutil.AssertAFGateAudit(t, env, taskID, map[string]string{"aj_unserved_gate": "escalate"})
	if t.Failed() {
		return
	}

	rows := ajWaitQueueSettled(t, env, taskID, e2eutil.WorkerTerminalTimeout)
	if len(rows) != 1 {
		t.Errorf("AJ arm09 task 1000000000000011: task_queue rows = %d, want exactly 1: %s",
			len(rows), ajQueueSnapshot(t, env, taskID))
	} else if rows[0].status == "leased" {
		t.Errorf("AJ arm09 task 1000000000000011: escalated queue row status = %q; an escalation must release the lease",
			rows[0].status)
	}
	t.Logf("AJ arm09 task 1000000000000011: task_queue rows=%s", ajQueueSnapshot(t, env, taskID))
}

// ajArm10RedispatchColdSession pins [internal reference].
//
// BOUNDARY: the daemon tool's response on the ORIGINAL MCP session — the one
// created during env setup, before .weft/daemon.db existed. The fix replaced a
// boot-time os.Stat gate with a provider attached unconditionally and opened
// lazily on first use.
//
// THE PREMISE IS ASSERTED FIRST, and this is what makes the arm non-vacuous: if
// daemon.db already existed when the session started, the old boot-time gate
// would have passed and the redispatch would succeed for an unrelated reason.
//
// This reproduces test/e2e/aj_daemon_db_lazy_test.go's premise WITHOUT its
// budget-tuning UPDATE: escalation is reached through the unavailable-policy
// gate (the same shared scenario as arms 06/09), so no task or workflow state
// is injected with SQL.
func ajArm10RedispatchColdSession(t *testing.T, h e2eutil.CapstoneHost) {
	env, taskID := ajEscalationEnv(t, h.Binary)

	// PREMISE: daemon.db must not exist at the moment the original session was
	// started. newLocalWorkerEnv starts that session internally, so the check
	// must follow construction and precede any escalation.
	daemonDB := ajDaemonDBPath(env.Root)
	if _, err := os.Stat(daemonDB); err == nil {
		t.Fatalf("AJ arm10 task 1000000000000012: premise violated — %s already exists when the original MCP session "+
			"was started; the boot-time-gate defect cannot be exercised", daemonDB)
	} else if !os.IsNotExist(err) {
		t.Fatalf("AJ arm10 task 1000000000000012: stat %s: %v", daemonDB, err)
	}

	ajEscalateToTerminal(t, h, env, taskID)

	// The escalation had a side effect the fix depends on: the plugin-side
	// writer created daemon.db. If it did not, redispatch could not succeed for
	// any reason and the arm would be observing the wrong thing.
	if _, err := os.Stat(daemonDB); err != nil {
		t.Fatalf("AJ arm10 task 1000000000000012: the escalating worker did not create %s: %v", daemonDB, err)
	}

	// THE BOUNDARY: redispatch on the ORIGINAL session. A refusal carries the
	// tool's own error text so the exact string ("escalation provider not
	// configured") is visible in the failure output.
	raw := env.MCP.CallTool("daemon", map[string]any{
		"action": "redispatch", "task_id": taskID, "model": "gpt-5", "executor": "codex",
	})
	if res := e2eutil.ParseToolResult(t, raw); res.IsError {
		text := ""
		if len(res.Content) > 0 {
			text = res.Content[0].Text
		}
		t.Fatalf("AJ arm10 task 1000000000000012: redispatch refused on the ORIGINAL MCP session (started before "+
			"daemon.db existed); tool error text=%q — the escalation provider must be attached unconditionally and "+
			"opened lazily, not gated on a boot-time existence check", text)
	}
	if got := e2eutil.ToolObject(t, raw)["status"]; got != "redispatched" {
		t.Fatalf("AJ arm10 task 1000000000000012: redispatch status = %v, want redispatched (%s)", got, raw)
	}
	t.Logf("AJ arm10 task 1000000000000012: redispatch succeeded on the session that predates %s", daemonDB)
}
