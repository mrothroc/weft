package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

type nativeOutcomeWorkspace struct {
	root    string
	fail    bool
	opts    []executor.ProvisionOpts
	cleaned int
}

func (p *nativeOutcomeWorkspace) Provision(_ context.Context, o executor.ProvisionOpts) (*executor.Workspace, error) {
	p.opts = append(p.opts, o)
	if err := os.WriteFile(filepath.Join(p.root, "evidence"), []byte("owned engine evidence"), 0600); err != nil {
		return nil, err
	}
	ws := &executor.Workspace{RootDir: p.root, TaskID: o.TaskID, Mode: executor.ModeTmpdir}
	if p.fail {
		return ws, errors.New("owned partial provision failed")
	}
	return ws, nil
}
func (p *nativeOutcomeWorkspace) Cleanup(_ context.Context, _ *executor.Workspace) error {
	p.cleaned++
	return os.Remove(filepath.Join(p.root, "evidence"))
}

type nativeOutcomeGate func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error)

func (g nativeOutcomeGate) RunGates(ctx context.Context, n []string, s gate.StageOutput) (*gate.RunResult, error) {
	return g(ctx, n, s)
}

type nativeWithoutRecorder struct {
	executor.TaskSource
	b *nativeProducerWorker
}

func (b nativeWithoutRecorder) EnterWorkflowState(ctx context.Context, t, from, to string) error {
	return b.b.EnterWorkflowState(ctx, t, from, to)
}

func nativeConfiguredRun(t *testing.T, ctx context.Context, cfg worker.RunOnceConfig, l executor.TaskLease, a worker.TaskLeaser) <-chan nativeOnceResult {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan nativeOnceResult, 1)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		o, e := worker.NewRunOnceExecutor(cfg).RunOnce(ctx, worker.RunInput{Lease: l, Authority: a, RenewalCadence: 10 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
		done <- nativeOnceResult{o, e}
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(30 * time.Second):
			t.Error("outcome run did not join")
		}
	})
	return done
}

func nativeOutcomeCase(t *testing.T, kind string) {
	f := newNativeProducerFixture(t)
	id := f.task("outcome " + kind)
	if kind != "ack" {
		f.workflow()
	}
	if kind == "timeout" || kind == "refused_timeout" {
		f.deps.BootConfig.ExecutionTimeout = 50 * time.Millisecond
	}
	f.pass(1)
	if kind == "ack" {
		// Model a persisted pool entry from before workflows were required.
		// The flat runner acknowledges before provisioning.
		f.write("UPDATE task_queue SET task_spec=CAST(json_remove(task_spec, '$.workflow') AS BLOB) WHERE task_id=? AND status='pending'", id)
	}
	b, lease, a := f.clockedLease(t, nil)
	if kind == "ack" && lease.Workflow != nil {
		t.Fatal("legacy acknowledgment fixture leased a workflow")
	}
	slots, err := f.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), f.root)
	if err != nil || len(slots) != 1 {
		t.Fatalf("admission %v %v", slots, err)
	}
	admission, err := f.deps.AdmissionJournal.SchedulerAdmission(t.Context(), slots[0])
	if err != nil || admission.SessionRef == "" {
		t.Fatalf("session missing %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	var order []string
	var reports []string
	var audits []executor.GateEvaluationRecord
	var result executor.RunResult
	var event executor.EscalationEvent
	var failure string
	refused := strings.HasPrefix(kind, "refused_")
	cause := fmt.Errorf("outer native delivery: %w", &executor.HandledRunError{Reason: "owned delivery acknowledgment unavailable"})
	f.wire = func(ctx context.Context, m string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if kind == "ack" && m == hostproto.MethodWorkerAck {
			return nil, errors.New("owned acknowledgment refused")
		}
		terminal := ""
		switch m {
		case coreproto.MethodWorkerComplete:
			terminal = "complete"
		case coreproto.MethodWorkerFail:
			terminal = "fail"
		case coreproto.MethodWorkerEscalate:
			terminal = "escalate"
		}
		if terminal != "" {
			mu.Lock()
			reports = append(reports, terminal)
			order = append(order, terminal)
			switch terminal {
			case "complete":
				var p coreproto.WorkerCompleteParams
				if e := json.Unmarshal(raw, &p); e != nil {
					mu.Unlock()
					return nil, e
				}
				result = p.Result
			case "fail":
				var p coreproto.WorkerFailParams
				if e := json.Unmarshal(raw, &p); e != nil {
					mu.Unlock()
					return nil, e
				}
				failure = p.Reason
			case "escalate":
				var p coreproto.WorkerEscalateParams
				if e := json.Unmarshal(raw, &p); e != nil {
					mu.Unlock()
					return nil, e
				}
				event = p.Event
			}
			mu.Unlock()
			if refused {
				cancel()
				return nil, cause
			}
		}
		if m == hostproto.MethodWorkerGateEvaluation {
			if kind == "audit_refused" {
				return nil, errors.New("owned audit refused")
			}
			data, e := next(ctx, m, raw)
			if e != nil {
				return nil, e
			}
			var p hostproto.WorkerGateEvaluationParams
			if e = json.Unmarshal(raw, &p); e != nil {
				return nil, e
			}
			mu.Lock()
			audits = append(audits, p.Record)
			order = append(order, "audit:"+p.Record.Outcome)
			mu.Unlock()
			return data, nil
		}
		return next(ctx, m, raw)
	}
	var engines, gates atomic.Int32
	g := nativeOutcomeGate(func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
		n := gates.Add(1)
		switch kind {
		case "gate_error":
			return nil, errors.New("owned malformed gate evidence")
		case "unavailable", "audit_refused", "audit_missing":
			return nil, &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("owned gate offline")}
		}
		rejected := kind == "budget" || kind == "refused_escalate" || (kind == "revision_complete" && n == 1)
		return &gate.RunResult{Accepted: !rejected, GateFamilyName: "inspect", Results: []gate.GateResult{{GateName: "inspect", Passed: !rejected}}, Violations: []gate.Violation{{Type: "correctness", Description: "owned rejected finding"}}}, nil
	})
	engine := nativeProducerEngine(func(c context.Context, l executor.TaskLease, w *executor.Workspace) (gate.StageOutput, error) {
		engines.Add(1)
		if l.TaskID != id || w.TaskID != id || w.RootDir != f.root {
			return gate.StageOutput{}, errors.New("wrong outcome task/workspace")
		}
		switch kind {
		case "engine", "refused_fail":
			return gate.StageOutput{}, errors.New("owned engine failed")
		case "timeout", "refused_timeout":
			<-c.Done()
			return gate.StageOutput{}, c.Err()
		case "cancel":
			cancel()
			<-c.Done()
			return gate.StageOutput{}, c.Err()
		}
		return gate.StageOutput{Data: "owned previous output"}, nil
	})
	var runtime executor.RuntimeEngine = engine
	if kind == "engine_escalate" || kind == "eof" {
		runtime = nativeEventRuntime(t, nativeEventExecutor(func(_ context.Context, root string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
			engines.Add(1)
			if root != f.root || q.Task.ID != id {
				return nil, errors.New("event input identity lost")
			}
			ch := make(chan iexecutor.Event, 1)
			if kind == "engine_escalate" {
				ch <- iexecutor.EscalateEvent{Action: iexecutor.ActionEscalate, TaskID: id, Question: "Which exact owned policy should apply?"}
			}
			close(ch)
			return ch, nil
		}))
	}
	p := &nativeOutcomeWorkspace{root: f.root, fail: kind == "provision"}
	var source executor.TaskSource = b
	if kind == "audit_missing" {
		source = nativeWithoutRecorder{TaskSource: b, b: b}
	}
	factory := func(string) (executor.RuntimeEngine, error) { return runtime, nil }
	wr := worker.NewWorkflowRunner(source, factory, p, g)
	done := nativeConfiguredRun(t, ctx, worker.RunOnceConfig{Reporter: source, Provisioner: p, EngineFactory: factory, Gates: g, Workflow: wr, Locker: b, LockerID: "carrying-worker"}, *lease, a)
	out := nativeAwait(t, done)
	mu.Lock()
	gotReports := append([]string(nil), reports...)
	gotOrder := append([]string(nil), order...)
	gotAudits := append([]executor.GateEvaluationRecord(nil), audits...)
	mu.Unlock()
	want := "complete"
	switch kind {
	case "ack", "provision", "engine", "timeout", "gate_error", "refused_fail", "refused_timeout", "eof":
		want = "fail"
	case "budget", "unavailable", "refused_escalate", "engine_escalate":
		want = "escalate"
	case "audit_refused", "audit_missing", "cancel":
		want = ""
	}
	if want == "" {
		if len(gotReports) != 0 || out.observation.Terminal.Attempted {
			t.Fatalf("unsubmitted outcome sent terminal: %+v %v %v", out.observation, out.err, gotReports)
		}
	} else if !reflect.DeepEqual(gotReports, []string{want}) || out.observation.Terminal.Kind != executor.TerminalReportKind(want) {
		t.Fatalf("report choice=%v want=%s observation=%+v err=%v", gotReports, want, out.observation, out.err)
	}
	if refused {
		var terminal *executor.TerminalReportError
		if !errors.As(out.err, &terminal) || terminal.Report != executor.TerminalReportKind(want) || out.observation.Terminal.Confirmed || !strings.Contains(out.err.Error(), "owned delivery acknowledgment unavailable") {
			t.Fatalf("cancel hid wrapped terminal %s refusal: %+v %v", want, out.observation, out.err)
		}
	} else if want != "" && !out.observation.Terminal.Confirmed {
		t.Fatalf("terminal not accepted: %+v %v order=%v", out.observation, out.err, gotOrder)
	}
	if kind == "audit_refused" || kind == "audit_missing" {
		var recovery *executor.GateEvaluationRecoveryError
		if !errors.As(out.err, &recovery) {
			t.Fatalf("audit refusal lost typed recovery: %v", out.err)
		}
	}
	if kind == "cancel" && !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancellation misclassified %v", out.err)
	}
	if kind == "timeout" {
		if !errors.Is(out.err, executor.ErrExecutionTimeout) || !strings.Contains(failure, "EXECUTION_TIMEOUT") {
			t.Fatalf("timeout lost typed cause/report %q %v", failure, out.err)
		}
	}
	if kind == "provision" {
		var preparation *executor.WorkspaceProvisionError
		if !errors.As(out.err, &preparation) || !strings.Contains(failure, "owned partial provision failed") {
			t.Fatalf("preparation diagnostic lost %q %v", failure, out.err)
		}
	}
	if kind == "engine" && (!strings.Contains(failure, "owned engine failed") || f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='failed'", id) != 1) {
		t.Fatalf("engine failure lost task/cause %q", failure)
	}
	if kind == "eof" && !strings.Contains(failure, "no completion event received") {
		t.Fatalf("EOF fabricated completion: %q", failure)
	}
	if kind == "revision_complete" && (engines.Load() != 2 || gates.Load() != 2 || result.RevisionCount != 1 || !reflect.DeepEqual(gotOrder, []string{"audit:rejected", "audit:passed", "complete"})) {
		t.Fatalf("revision sequence engines=%d gates=%d result=%+v order=%v", engines.Load(), gates.Load(), result, gotOrder)
	}
	if kind == "budget" {
		if engines.Load() != 11 || gates.Load() != 11 || len(gotAudits) != 11 || event.TaskID != id || event.Reason != executor.EscalationReasonBudgetExhausted || event.RevisionBudget != 10 || event.RevisionCount != 10 {
			t.Fatalf("budget not lease-wide: engine=%d gates=%d audits=%d event=%+v", engines.Load(), gates.Load(), len(gotAudits), event)
		}
		for i, r := range gotAudits {
			if r.TaskID != id || r.Attempt != i+1 || r.Outcome != "rejected" || gotOrder[i] != "audit:rejected" {
				t.Fatalf("budget audit %d %+v order=%v", i, r, gotOrder)
			}
		}
	}
	if kind == "engine_escalate" && (event.TaskID != id || event.Question != "Which exact owned policy should apply?" || engines.Load() != 1 || gates.Load() != 0) {
		t.Fatalf("engine question lost: %+v engines=%d gates=%d", event, engines.Load(), gates.Load())
	}
	if want == "escalate" && !refused {
		if f.count("SELECT count(*) FROM pending_escalations WHERE task_id=? AND json_extract(event_json,'$.question')=?", id, event.Question) != 1 || f.count("SELECT count(*) FROM tasks WHERE id=? AND status='escalated' AND claimed_by=''", id) != 1 {
			t.Fatalf("exact task was not paused with one durable question: %+v", event)
		}
	}
	if kind == "ack" {
		if len(p.opts) != 0 || engines.Load() != 0 {
			t.Fatal("failed ack reached provision/execution")
		}
	} else {
		if len(p.opts) != 1 || !p.opts[0].Equal(executor.ProvisionOptsFromLease(*lease)) {
			t.Fatalf("lease provision fields lost: %+v want=%+v", p.opts, executor.ProvisionOptsFromLease(*lease))
		}
	}
	// Acceptance authorizes ordinary teardown; uncertainty, audit recovery and escalation retain evidence.
	retained := refused || want == "escalate" || want == ""
	if kind != "ack" {
		_, e := os.Stat(filepath.Join(f.root, "evidence"))
		if (e == nil) != retained || p.cleaned != map[bool]int{true: 0, false: 1}[retained] {
			t.Fatalf("workspace evidence kept=%v cleaned=%d want-retained=%v err=%v", e == nil, p.cleaned, retained, e)
		}
	}
	if !refused && want != "" {
		if f.count("SELECT count(*) FROM work_sessions WHERE id=? AND status!='active'", admission.SessionRef) != 1 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_feedback'") != 1 {
			t.Fatal("terminal did not close exact correlated session and feedback once")
		}
		f.reconcile()
		if f.capacity() != 0 {
			t.Fatal("accepted terminal failed to retire routing capacity")
		}
	} else if f.capacity() != 1 {
		t.Fatal("unknown/unsubmitted run lost durable recovery ownership")
	}
}

func nativeOutcomePrecedence(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportComplete, executor.TerminalReportFail, executor.TerminalReportEscalate} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, &executor.HandledRunError{Reason: "nested reporter cause"}} {
			wrapped := fmt.Errorf("outer: %w", &executor.TerminalReportError{Report: kind, Err: cause})
			got := executor.ResolveRunOutcome(ctx, wrapped)
			var terminal *executor.TerminalReportError
			if !errors.As(got, &terminal) || terminal.Report != kind || !errors.Is(got, cause) {
				t.Fatalf("cancel overwrote typed %s refusal: %v", kind, got)
			}
		}
	}
	for _, cause := range []error{&executor.HandledRunError{Reason: "CREDENTIAL_LEAK"}, &executor.HandledRunError{Reason: "BUDGET_EXHAUSTED"}, &executor.ExecutionTimeoutError{}, &executor.GateEvaluationRecoveryError{Err: context.Canceled}, &executor.WorkspaceProvisionError{Err: errors.New("preparation unavailable")}, errors.New("invalid unavailable policy"), context.DeadlineExceeded} {
		got := executor.ResolveRunOutcome(ctx, cause)
		if !errors.Is(got, cause) {
			t.Fatalf("parent cancellation hid typed diagnostic %T: %v", cause, got)
		}
	}
}
