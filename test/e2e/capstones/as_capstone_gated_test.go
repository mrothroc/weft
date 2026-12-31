//go:build unix

package capstones

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// asSchedulerWorkflowFixture creates isolated work for the stock workflow. The
// scheduler submits it through Service to a separately started worker.
func asSchedulerWorkflowFixture(t *testing.T, binary, title string) (*asFixture, string) {
	t.Helper()
	f := newASFixture(t, binary)
	p := f.cli.Project(t)
	releaseID := e2eutil.LocalID(t, f.cli.Object(t, "releases", "create", "--name", "as-gated-releases", "--project-id", p))
	taskID := f.cli.Task(t, p, title)
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields",
		`{"acceptance_criteria":"the task reaches the selected gated disposition","estimated_hours":1}`)
	f.cli.Run(t, "tasks", "update", "--task-id", taskID, "--update-fields", `{"release_id":"`+releaseID+`"}`)
	f.cli.Run(t, "releases", "update", "--release-id", releaseID, "--status", "in_progress")
	if got := asReleaseIDOf(t, f, taskID); got != releaseID {
		t.Fatalf("instrument: task release scope=%q want %q", got, releaseID)
	}
	return f, taskID
}

// asDeclareSchedulerVerification prepares a policy for the fake engine to copy
// into its temporary execution root. The scheduler still dispatches the stock
// workflow from the project root. The live tier-1 file uses the same workflow
// with name-only gate declarations, as required by the project loader.
func asDeclareSchedulerVerification(t *testing.T, f *asFixture) {
	t.Helper()
	stock, err := os.ReadFile(filepath.Join(f.cli.Root, ".weft", "workflows", "default.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(stock, &doc); err != nil {
		t.Fatal(err)
	}
	fields := doc.Content[0].Content
	for i := 0; i < len(fields); i += 2 {
		if fields[i].Value != "gates" {
			continue
		}
		gates := fields[i+1].Content
		for j := 1; j < len(gates); j += 2 {
			*gates[j] = yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
		}
		break
	}
	workflow, err := yaml.Marshal(&doc)
	if err != nil {
		t.Fatal(err)
	}
	// The fake emits a success message and a trace, leaving the required result absent.
	workflow = append(workflow, "\nverification:\n  commands:\n    - [/bin/test, -s, implementation.txt]\n"...)
	path := filepath.Join(t.TempDir(), "process.yaml")
	if err := os.WriteFile(path, workflow, 0600); err != nil {
		t.Fatal(err)
	}
	f.cli.Env = e2eutil.SetEnv(f.cli.Env, "AS_ENGINE_VERIFICATION_WORKFLOW", path)
}

// asSchedulerWorkerRegistryExecutor proves scheduler admission reaches a worker
// engine under the stock workflow, with durable transfer and terminal feedback.
func asSchedulerWorkerRegistryExecutor(t *testing.T, binary string) {
	t.Helper()
	t.Run("cause-oracle", asStressCauseControls)
	f, taskID := asSchedulerWorkflowFixture(t, binary, "as h gated registry executor")
	// The stock artifact check repeats the same finding on every revision.
	// Withhold only metrics so WEAK_ENGINE cannot preempt budget exhaustion.
	asInstallShadowPlugin(t, f, daemonproto.MethodMetrics)
	asDeclareSchedulerVerification(t, f)
	// The engine must RUN to completion for this arm: release it up front so the
	// block-on-release fake codex does not hang the run.
	f.releaseEngine(t)

	asWriteSchedulerDaemonConfig(t, f, "30s")
	f.startWorker(t)
	stop := asSchedulerStart(t, f)
	defer stop()
	defer func() {
		stop()
		f.stopWorker(t)
		asRecordStressCause(t, f, taskID, "gate", f.execLines(t))
	}()

	lines := f.waitExecLines(t, 1, 45*time.Second)
	if !asHasLine(lines, "start "+taskID) {
		t.Fatalf("the registry executor never reached the engine for the leased task %s; exec log=%v", taskID, lines)
	}

	// A durable transfer receipt proves the scheduler submitted this run;
	// accepted worker feedback below is its single terminal settlement.
	var transfers int
	if err := f.db.QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_transfer' AND json_extract(binding,'$.task_id')=?`, taskID).Scan(&transfers); err != nil || transfers != 1 {
		t.Fatalf("scheduler transfer count=%d err=%v", transfers, err)
	}

	// WAIT for the run to reach a terminal transition before asserting it did not
	// COMPLETE: reading immediately after the engine start would make "did not
	// complete" vacuous (nothing has happened yet).
	deadline := time.Now().Add(45 * time.Second)
	for !asTerminalReached(f.transitions(t, taskID)) {
		if time.Now().After(deadline) {
			t.Fatalf("the gated run for %s reached no terminal transition within the bound; transitions=%v", taskID, f.transitions(t, taskID))
		}
		time.Sleep(25 * time.Millisecond)
	}

	if status := f.taskStatus(t, taskID); status == "completed" {
		t.Errorf("the gated run completed on the disposable fake output; the process gate cannot have evaluated it")
	}
	for _, tr := range f.transitions(t, taskID) {
		if tr.ToStatus == "completed" {
			t.Errorf("a completed transition was recorded for %s: %+v", taskID, tr)
		}
	}

	// The rejected verification gate exhausts the run's revision budget. Its
	// canonical disposition is one ESCALATED transition whose escalation reason
	// is BUDGET_EXHAUSTED; an intermediate blocked record would make the
	// disposition ambiguous.
	asAssertSingleBudgetEscalation(t, f, taskID)

	// Preserve the exact terminal cause for the stress oracle.
	t.Logf("h: engine reached for %s; status=%s queue=%s blockedReason=%q transitions=%v",
		taskID, f.taskStatus(t, taskID), asQueueStatusOf(t, f, taskID),
		asLatestBlockedReason(t, f, taskID), f.transitions(t, taskID))
	var feedback int
	if err := f.db.QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback' AND json_extract(binding,'$.task_id')=?`, taskID).Scan(&feedback); err != nil || feedback != 1 {
		t.Fatalf("worker feedback count=%d err=%v", feedback, err)
	}
	stop()
	f.stopWorker(t)
}

// asAssertSingleBudgetEscalation pins the canonical outcome of a gated run that
// exhausts its revision budget: exactly one terminal status transition, into
// escalated, with no intermediate blocked record, and an escalation event whose
// canonical reason is BUDGET_EXHAUSTED. The work status at exhaustion is
// in_progress, so the recorded edge is in_progress -> escalated — not the
// claimed -> escalated the acceptance criterion names descriptively.
func asAssertSingleBudgetEscalation(t *testing.T, f *asFixture, taskID string) {
	t.Helper()
	var terminals []asTransition
	blocked := 0
	for _, tr := range f.transitions(t, taskID) {
		switch tr.ToStatus {
		case "blocked", "escalated", "completed":
			terminals = append(terminals, tr)
		}
		if tr.ToStatus == "blocked" {
			blocked++
		}
	}
	if blocked != 0 {
		t.Errorf("budget-exhausted run recorded %d blocked transition(s), want 0: %+v", blocked, terminals)
	}
	if len(terminals) != 1 {
		t.Fatalf("budget-exhausted run recorded %d terminal transition(s), want exactly 1: %+v", len(terminals), terminals)
	}
	terminal := terminals[0]
	if terminal.ToStatus != "escalated" || terminal.FromStatus != "in_progress" {
		t.Fatalf("budget-exhausted terminal transition = %+v, want in_progress -> escalated", terminal)
	}
	var raw string
	if err := f.db.QueryRow(`SELECT event_json FROM pending_escalations WHERE task_id=? ORDER BY pause_id LIMIT 1`, taskID).Scan(&raw); err != nil {
		t.Fatalf("read budget escalation event: %v", err)
	}
	var event struct {
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(raw), &event); err != nil {
		t.Fatalf("decode budget escalation event: %v raw=%s", err, raw)
	}
	if event.Reason != executor.EscalationReasonBudgetExhausted {
		t.Fatalf("escalation reason = %q, want %q", event.Reason, executor.EscalationReasonBudgetExhausted)
	}
	t.Logf("budget outcome pinned: %+v reason=%s", terminal, event.Reason)
}

// asTerminalReached reports whether the status log records any terminal
// (blocked/escalated/completed) transition.
func asTerminalReached(transitions []asTransition) bool {
	for _, tr := range transitions {
		switch tr.ToStatus {
		case "blocked", "escalated", "completed":
			return true
		}
	}
	return false
}

// asSchedulerWorkerExecutionTimeout keeps the fake engine blocked and observes
// EXECUTION_TIMEOUT from the worker under the selected run's execution contract.
func asSchedulerWorkerExecutionTimeout(t *testing.T, binary string) {
	t.Helper()
	t.Run("cause-oracle", asStressCauseControls)
	f, taskID := asSchedulerWorkflowFixture(t, binary, "as f gated execution timeout")
	// NO releaseEngine: the fake codex blocks until the fixture teardown removes
	// the root, which is what makes the timeout the only terminator.

	asWriteSchedulerDaemonConfig(t, f, "2s")
	f.startWorker(t)
	stop := asSchedulerStart(t, f)
	// Explicit explicit stop before the leftover-process check below; the stop is
	// idempotent and also registered with t.Cleanup.
	stopped := false
	defer func() {
		if !stopped {
			stop()
			f.stopWorker(t)
		}
		asRecordStressCause(t, f, taskID, "timeout", f.execLines(t))
	}()

	lines := f.waitExecLines(t, 1, 45*time.Second)
	if !asHasLine(lines, "start "+taskID) {
		t.Fatalf("the engine never started for the timed-out gated task %s; exec log=%v", taskID, lines)
	}

	// Bound well above the 2s timeout, and the engine is never released.
	deadline := time.Now().Add(30 * time.Second)
	var reason string
	for time.Now().Before(deadline) {
		if reason = asLatestBlockedReason(t, f, taskID); reason == "EXECUTION_TIMEOUT" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if reason != "EXECUTION_TIMEOUT" {
		t.Fatalf("no blocked transition with reason EXECUTION_TIMEOUT for %s; got %q; transitions=%v exec=%v",
			taskID, reason, f.transitions(t, taskID), f.execLines(t))
	}
	if status := f.taskStatus(t, taskID); status == "completed" {
		t.Errorf("the timed-out gated run completed; a blocked timeout must not read as success (status=%s)", status)
	}

	stop()
	f.stopWorker(t)
	stopped = true
	asNoProcessesInRoot(t, f.cli.Root)
}

type asStressReceipt struct {
	Kind    string          `json:"kind"`
	Binding json.RawMessage `json:"binding"`
	Receipt json.RawMessage `json:"receipt"`
}

type asStressCause struct {
	Task          string                   `json:"task"`
	Kind          string                   `json:"kind"`
	EngineStarted bool                     `json:"engine_started"`
	Transitions   []asTransition           `json:"transitions"`
	Blocked       string                   `json:"blocked_reason"`
	Escalations   []json.RawMessage        `json:"escalation_events"`
	Receipts      []asStressReceipt        `json:"receipts"`
	Gates         []e2eutil.GateEvaluation `json:"gates"`
	Failures      []json.RawMessage        `json:"progress_failures"`
	Diagnostics   map[string]string        `json:"diagnostics"`
	Verdict       string                   `json:"cause_verdict"`
}

// validate is shared by actual stress samples and synthetic false-green controls.
func (a asStressCause) validate() error {
	if a.Task == "" || !a.EngineStarted || !asTerminalReached(a.Transitions) {
		return fmt.Errorf("missing engine or terminal evidence")
	}
	worker := a.Diagnostics["worker"]
	if !strings.Contains(worker, "task leased") || !strings.Contains(worker, a.Task) {
		return fmt.Errorf("missing same-run diagnostic positive control")
	}
	terminalLog := false
	for _, line := range strings.Split(worker, "\n") {
		if !strings.Contains(line, a.Task) {
			continue
		}
		for _, marker := range []string{"task outcome handled", "task execution timed out", "runtime error", "task completed", "terminal report"} {
			terminalLog = terminalLog || strings.Contains(line, marker)
		}
	}
	if !terminalLog {
		return fmt.Errorf("missing same-run worker terminal outcome")
	}
	counts := map[string]int{}
	run := ""
	for _, receipt := range a.Receipts {
		var binding struct {
			TaskID string `json:"task_id"`
			RunID  string `json:"run_id"`
		}
		if err := json.Unmarshal(receipt.Binding, &binding); err != nil || binding.TaskID != a.Task || binding.RunID == "" {
			return fmt.Errorf("unattributed dispatch receipt")
		}
		if run != "" && run != binding.RunID {
			return fmt.Errorf("ambiguous acquisition receipts")
		}
		run = binding.RunID
		counts[receipt.Kind]++
	}
	if counts["scheduler_transfer"] != 1 || counts["scheduler_feedback"] != 1 {
		return fmt.Errorf("missing unique transfer or terminal acknowledgment")
	}
	// Recovered busy diagnostics are allowed. A failed acknowledgment is not.
	causes, _ := json.Marshal(struct {
		Transitions []asTransition
		Escalations []json.RawMessage
		Failures    []json.RawMessage
	}{a.Transitions, a.Escalations, a.Failures})
	for _, text := range []string{string(causes), worker, a.Diagnostics["scheduler"]} {
		upper := strings.ToUpper(text)
		for _, forbidden := range []string{"CANNOT CONFIRM LEASE RENEWAL", "PROGRESS_REPORT_UNAVAILABLE", "PROGRESS_REPORT_REFUSED", "TERMINAL_REPORT_UNCONFIRMED", "TERMINAL REPORT UNCONFIRMED", "TERMINAL COMPLETE REPORT REFUSED", "TERMINAL FAIL REPORT REFUSED", "TERMINAL ESCALATE REPORT REFUSED", "WORKER REFUSES EXECUTION: RENEWAL UNAVAILABLE"} {
			if strings.Contains(upper, forbidden) {
				return fmt.Errorf("unconfirmed workflow or progress cause: %s", forbidden)
			}
		}
	}
	if len(a.Failures) != 0 {
		return fmt.Errorf("progress acknowledgment failed")
	}
	for _, transition := range a.Transitions {
		if transition.ToStatus == "completed" {
			return fmt.Errorf("unexpected successful terminal transition")
		}
	}
	switch a.Kind {
	case "timeout":
		for _, transition := range a.Transitions {
			if transition.ToStatus == "blocked" && transition.Reason == "EXECUTION_TIMEOUT" && a.Blocked == transition.Reason {
				return nil
			}
		}
		return fmt.Errorf("missing exact execution-timeout cause")
	case "gate":
		rejected := false
		for _, evaluation := range a.Gates {
			if evaluation.TaskID == a.Task && evaluation.GateName == "verification" && evaluation.Outcome == executor.GateEvaluationOutcomeRejected && !evaluation.Passed && evaluation.ProgressID != "" && evaluation.EvaluationID != "" {
				rejected = true
			}
		}
		if !rejected {
			return fmt.Errorf("missing acknowledged verification-gate rejection")
		}
		upper := strings.ToUpper(string(causes))
		if strings.Contains(upper, "BUDGET_EXHAUSTED") || strings.Contains(upper, "HUMAN_REVIEW_REQUESTED") || strings.Contains(upper, "GATE REJECT") || strings.Contains(upper, "GATE VIOLATION") {
			return nil
		}
		return fmt.Errorf("missing corresponding gate terminal explanation")
	default:
		return fmt.Errorf("unknown intended terminal cause")
	}
}

func asRecordStressCause(t *testing.T, f *asFixture, taskID, kind string, lines []string) {
	t.Helper()
	a := asStressCause{Task: taskID, Kind: kind, EngineStarted: asHasLine(lines, "start "+taskID), Transitions: f.transitions(t, taskID), Blocked: asLatestBlockedReason(t, f, taskID), Diagnostics: map[string]string{}}
	for _, name := range []string{"worker", "scheduler"} {
		data, err := os.ReadFile(filepath.Join(f.cli.Root, name+"-stderr.log"))
		if err != nil {
			t.Fatalf("stress cause diagnostics: %v", err)
		}
		a.Diagnostics[name] = string(data)
	}
	rows, err := f.db.Query(`SELECT effect_kind,binding,receipt FROM dispatch_lifecycle_receipts WHERE effect_kind IN ('scheduler_transfer','scheduler_feedback') AND json_extract(binding,'$.task_id')=? ORDER BY rowid`, taskID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var receipt asStressReceipt
		var binding, raw string
		if err := rows.Scan(&receipt.Kind, &binding, &raw); err != nil {
			t.Fatal(err)
		}
		receipt.Binding = json.RawMessage(binding)
		receipt.Receipt = json.RawMessage(raw)
		a.Receipts = append(a.Receipts, receipt)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []struct {
		sql  string
		dest *[]json.RawMessage
	}{
		{`SELECT event_json FROM pending_escalations WHERE task_id=? ORDER BY pause_id`, &a.Escalations},
		{`SELECT notes FROM task_progress WHERE task_id=? AND notes LIKE '%progress_report_failure%' ORDER BY rowid`, &a.Failures},
	} {
		rows, err := f.db.Query(query.sql, taskID)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			*query.dest = append(*query.dest, json.RawMessage(raw))
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	a.Gates, err = e2eutil.ReadGateEvaluations(taskID, func(offset int) ([]byte, error) {
		return []byte(f.cli.Run(t, "tasks", "list_gate_evaluations", "--task-id", taskID, "--limit", "200", "--offset", fmt.Sprint(offset)).Out), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	verdict := a.validate()
	a.Verdict = "accepted"
	if verdict != nil {
		a.Verdict = verdict.Error()
	}
	artifact, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stress_terminal_cause=%s", artifact)
	if verdict != nil {
		t.Fatalf("stress oracle must reject unconfirmed or unattributed terminal causes: %v", verdict)
	}
}

func asStressCauseControls(t *testing.T) {
	base := asStressCause{Task: "task", Kind: "timeout", EngineStarted: true, Blocked: "EXECUTION_TIMEOUT", Transitions: []asTransition{{ToStatus: "blocked", Reason: "EXECUTION_TIMEOUT"}}, Diagnostics: map[string]string{"worker": "task leased task_id=task\ntask execution timed out task_id=task"}, Receipts: []asStressReceipt{{Kind: "scheduler_transfer", Binding: json.RawMessage(`{"task_id":"task","run_id":"run"}`)}, {Kind: "scheduler_feedback", Binding: json.RawMessage(`{"task_id":"task","run_id":"run"}`)}}}
	for _, name := range []string{"timeout", "gate", "recovered-busy", "workflow-busy", "progress-unavailable", "progress-refused", "unconfirmed-terminal", "missing-cause", "missing-gate", "missing-feedback", "missing-diagnostics", "ambiguous-acquisition"} {
		t.Run(name, func(t *testing.T) {
			a := base
			a.Receipts = append([]asStressReceipt(nil), base.Receipts...)
			a.Diagnostics = map[string]string{"worker": base.Diagnostics["worker"]}
			want := name == "timeout" || name == "gate" || name == "recovered-busy"
			switch name {
			case "gate", "missing-gate":
				a.Kind = "gate"
				a.Transitions = []asTransition{{ToStatus: "escalated", Reason: "BUDGET_EXHAUSTED"}}
				if name == "gate" {
					a.Gates = []e2eutil.GateEvaluation{{GateEvaluationRecord: executor.GateEvaluationRecord{TaskID: "task", GateName: "verification", Outcome: executor.GateEvaluationOutcomeRejected, EvaluationID: "evaluation"}, ProgressID: "receipt"}}
				}
			case "recovered-busy":
				a.Diagnostics["worker"] += " recovered SQLITE_BUSY"
			case "workflow-busy":
				a.Transitions = []asTransition{{ToStatus: "blocked", Reason: "WORKFLOW_FAILED: INTERNAL: cannot confirm lease renewal"}}
			case "progress-unavailable", "progress-refused":
				a.Diagnostics["worker"] += " PROGRESS_REPORT_" + strings.ToUpper(strings.TrimPrefix(name, "progress-"))
			case "unconfirmed-terminal":
				a.Diagnostics["worker"] += " TERMINAL_REPORT_UNCONFIRMED"
			case "missing-cause":
				a.Transitions = []asTransition{{ToStatus: "blocked", Reason: "unrelated infrastructure failure"}}
			case "missing-feedback":
				a.Receipts = a.Receipts[:1]
			case "missing-diagnostics":
				a.Diagnostics = nil
			case "ambiguous-acquisition":
				a.Receipts[1].Binding = json.RawMessage(`{"task_id":"task","run_id":"successor"}`)
			}
			if err := a.validate(); (err == nil) != want {
				t.Fatalf("stress oracle must reject unconfirmed or unattributed terminal causes: accepted=%t want=%t err=%v", err == nil, want, err)
			}
		})
	}
}

// asLatestBlockedReason returns the reason on the task's most recent transition
// INTO blocked ("" when there is none).
func asLatestBlockedReason(t *testing.T, f *asFixture, taskID string) string {
	t.Helper()
	var reason string
	err := f.db.QueryRow(
		`SELECT reason FROM task_status_log WHERE task_id=? AND to_status='blocked' ORDER BY rowid DESC LIMIT 1`,
		taskID).Scan(&reason)
	if err != nil {
		return ""
	}
	return reason
}

// asNoProcessesInRoot asserts no surviving process names the fixture root in its
// command line. The scheduler's descendants — the weft-local plugin child and
// the engine it spawned — all carry paths under the root, so a leftover is
// visible here even after t.TempDir's own removal would have caught the writer.
func asNoProcessesInRoot(t *testing.T, root string) {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pid=,command=").Output() // #nosec G204 -- fixed argv, no user input.
	if err != nil {
		t.Logf("could not list processes to check for leftovers: %v", err)
		return
	}
	var leftovers []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, root) {
			leftovers = append(leftovers, strings.TrimSpace(line))
		}
	}
	if len(leftovers) > 0 {
		t.Errorf("processes still reference the fixture root after teardown: %v", leftovers)
	}
}
