package pluginserver

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// This adapter is test transport only: every effect uses the real worker
// decoder, acquisition guard, TaskService and native transaction.
type schedulerExecutionBridge struct {
	b             *daemonWorkerBackend
	mu            sync.Mutex
	order         []string
	audits        []executor.GateEvaluationRecord
	lossAck       chan error
	renewalResult chan error
	audit         func(context.Context, executor.GateEvaluationRecord, func() error) error
	wire          func(context.Context, func(context.Context, json.RawMessage) (json.RawMessage, error), json.RawMessage) (json.RawMessage, error)
}

func (b *schedulerExecutionBridge) mark(s string) {
	b.mu.Lock()
	b.order = append(b.order, s)
	b.mu.Unlock()
}
func (b *schedulerExecutionBridge) call(ctx context.Context, fn func(context.Context, json.RawMessage) (json.RawMessage, error), p any, out any) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if b.wire != nil {
		raw, err = b.wire(ctx, fn, raw)
	} else {
		raw, err = fn(ctx, raw)
	}
	if err != nil {
		return cli.MapPluginWorkerError(ctx, err)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}
func (b *schedulerExecutionBridge) RenewLease(ctx context.Context, _ executor.LeaseRef) (out worker.LeaseRenewal, err error) {
	err = b.call(ctx, b.b.handleRenew, daemonproto.BindingFromContext(ctx), &out)
	err = daemonproto.DecodeRenewalError(ctx, err)
	if b.renewalResult != nil {
		b.renewalResult <- err
	}
	return out, err
}
func (b *schedulerExecutionBridge) DeclineLease(ctx context.Context, _ executor.LeaseRef) error {
	return b.call(ctx, b.b.handleDecline, daemonproto.BindingFromContext(ctx), nil)
}
func (b *schedulerExecutionBridge) AckTask(ctx context.Context, token string) error {
	b.mark("ack")
	return b.call(ctx, b.b.handleAck, hostproto.LeaseTokenParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token}, nil)
}
func (b *schedulerExecutionBridge) Progress(ctx context.Context, token string, pct int, msg string) error {
	return b.call(ctx, b.b.handleProgress, hostproto.WorkerProgressParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Percentage: pct, Message: msg}, nil)
}
func (b *schedulerExecutionBridge) Complete(ctx context.Context, token string, r executor.RunResult) error {
	// Flat execution fixtures otherwise never report a workflow edge. Admit
	// the checked edge under the same worker binding before their terminal report.
	binding, _ := executor.LeaseBindingFromContext(ctx)
	row, err := b.b.store.GetTask(ctx, binding.TaskID)
	if err != nil {
		return err
	}
	if row.Status == model.TaskStatusClaimed {
		if err := b.EnterWorkflowState(ctx, token, "claimed", "in_progress"); err != nil {
			return err
		}
	}
	b.mark("complete")
	return b.call(ctx, b.b.handleComplete, daemonproto.WorkerCompleteParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Result: r}, nil)
}

// AC 9: this direct test transport must forward trusted drain evidence to
// its declared provider; absence is unknown, even when the child was joined.
// Keep undeclared transport frames unchanged, as the production host does.
func (b *schedulerExecutionBridge) processDrain(ctx context.Context) *daemonproto.ProcessDrain {
	if !b.b.processDrainDeclared {
		return nil
	}
	d := executor.ProcessDrainEvidenceFromContext(ctx)
	return &daemonproto.ProcessDrain{State: d.State, Evidence: d.Evidence, Reason: d.Reason}
}
func (b *schedulerExecutionBridge) Fail(ctx context.Context, token, reason string) error {
	b.mark("fail:" + reason)
	return b.call(ctx, b.b.handleFail, daemonproto.WorkerFailParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Reason: reason, ProcessDrain: b.processDrain(ctx)}, nil)
}
func (b *schedulerExecutionBridge) Escalate(ctx context.Context, token string, e executor.EscalationEvent) error {
	b.mark("escalate")
	return b.call(ctx, b.b.handleEscalate, daemonproto.WorkerEscalateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), LeaseToken: token, Event: e, ProcessDrain: b.processDrain(ctx)}, nil)
}
func (b *schedulerExecutionBridge) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	return b.call(ctx, b.b.handleWorkflowState, hostproto.BoundWorkerWorkflowStateParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), WorkerWorkflowStateParams: daemonproto.WorkerWorkflowStateParams{LeaseToken: token, From: from, State: to}}, nil)
}
func (b *schedulerExecutionBridge) RecordGateEvaluation(ctx context.Context, r executor.GateEvaluationRecord) error {
	next := func() error {
		return b.call(ctx, b.b.handleGateEvaluation, hostproto.WorkerGateEvaluationParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), Record: r}, nil)
	}
	var err error
	if b.audit != nil {
		err = b.audit(ctx, r, next)
	} else {
		err = next()
	}
	if err == nil {
		b.mu.Lock()
		b.order = append(b.order, "audit:"+r.Outcome)
		b.audits = append(b.audits, r)
		b.mu.Unlock()
	}
	return err
}
func (b *schedulerExecutionBridge) LockTask(ctx context.Context, id, owner string) error {
	return b.call(ctx, b.b.handleExecutionLock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *schedulerExecutionBridge) UnlockTask(ctx context.Context, id, owner string) error {
	return b.call(ctx, b.b.handleExecutionUnlock, hostproto.LockParams{WorkerExecutionBinding: daemonproto.BindingFromContext(ctx), TaskID: id, LockerID: owner}, nil)
}
func (b *schedulerExecutionBridge) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	b.mark("loss:" + string(loss.Reason))
	err := b.call(ctx, b.b.handleLeaseLost, daemonproto.WorkerLeaseLostParams{Loss: loss, ProcessDrain: b.processDrain(ctx)}, nil)
	if b.lossAck != nil {
		b.lossAck <- err
	}
	return err
}

type schedulerRecordingCLI struct {
	binary          string
	bridge          *schedulerExecutionBridge
	mu              sync.Mutex
	quests          [][]byte
	prompts         []string
	stdoutTransform func(io.Writer, io.Writer) io.Writer
}

func (e *schedulerRecordingCLI) Execute(ctx context.Context, dir string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	prompt := cliexec.BuildQuestPrompt(q)
	raw, err := json.Marshal(q)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.quests = append(e.quests, raw)
	e.prompts = append(e.prompts, prompt)
	e.mu.Unlock()
	e.bridge.mark("engine")
	// buildSpec owns the single runner-tail append on this path, so the fixture
	// passes the body, as production opencode and pi do. e.prompts keeps the full
	// prompt the engine receives, so its Contains assertions stay meaningful.
	return (&cliexec.CLIExecutor{Binary: e.binary, Stdin: true, Prompt: cliexec.BuildQuestPromptBody(q), Timeout: 10 * time.Second, StdoutTransform: e.stdoutTransform}).Execute(ctx, dir, q)
}
func schedulerExecutionRunner(t *testing.T, b *schedulerExecutionBridge, engine executor.RuntimeEngine, gates executor.GateRunnerIface, root string) *worker.RunOnceExecutor {
	t.Helper()
	factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
	prov := renewalWorkspace{root: root}
	wf := worker.NewWorkflowRunner(b, factory, prov, gates)
	return worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: b, EngineFactory: factory, Provisioner: prov, Gates: gates, Workflow: wf, Locker: b, LockerID: "host-worker"})
}
func schedulerCLIEngine(t *testing.T, b *schedulerExecutionBridge, script string) (executor.RuntimeEngine, *schedulerRecordingCLI) {
	t.Helper()
	path := t.TempDir() + "/engine"
	executortest.WriteFakeEngine(t, path, script)
	e := &schedulerRecordingCLI{binary: path, bridge: b}
	reg := iexecutor.NewExecutorRegistry()
	reg.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return e, nil })
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "engine", Adapter: "fixture"}}); err != nil {
		t.Fatal(err)
	}
	engine, err := runcomposition.EngineFactoryFromRegistry(reg)("engine")
	if err != nil {
		t.Fatal(err)
	}
	return engine, e
}

// TestSchedulerRecordingCLIPromptCarriesOneRunnerTail guards the fixture itself.
// Production opencode and pi pass BuildQuestPromptBody and let buildSpec append
// the runner tail once, so the recording CLI must do the same. The fake child
// captures its own stdin, so the assertion is on what the engine actually
// receives, not on the fixture's recorded copy.
func TestSchedulerRecordingCLIPromptCarriesOneRunnerTail(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\ncat > \"${0%/*}/child-stdin\"\nprintf 'previous engine output'\n")
	record := &schedulerRecordingCLI{binary: binary, bridge: &schedulerExecutionBridge{}}
	quest := &iexecutor.Quest{
		Task:     iexecutor.TaskIdentity{ID: "fixture", Title: "Fixture", Description: "do the work"},
		Revision: &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []iexecutor.GateFinding{{Severity: "error", Message: "repair"}}},
		Limits:   iexecutor.RunLimits{Deadline: time.Now().Add(42 * time.Minute), RevisionUsed: 1, RevisionLimit: 3},
	}
	ch, err := record.Execute(t.Context(), dir, quest)
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	stdin, err := os.ReadFile(filepath.Join(dir, "child-stdin"))
	if err != nil {
		t.Fatalf("reading child stdin: %v", err)
	}
	if n := strings.Count(string(stdin), "## Limits"); n != 1 {
		t.Fatalf("child stdin carries %d limits blocks; want 1:\n%s", n, stdin)
	}
	if n := strings.Count(string(stdin), "BEGIN REVIEW DATA"); n > 1 {
		t.Fatalf("child stdin carries %d review blocks; want at most 1:\n%s", n, stdin)
	}
}

func schedulerRunLease(ctx context.Context, r *worker.RunOnceExecutor, b *schedulerExecutionBridge, lease daemonproto.WorkerLeaseResult) (worker.RunObservation, error) {
	return r.RunOnce(ctx, worker.RunInput{Lease: lease.ToTaskLease(), Authority: b, RenewalCadence: 100 * time.Millisecond, NextSequence: 1, ResultExpectation: "observational"})
}

func TestSchedulerProducer_WorkerExecution(t *testing.T) {
	f := newRedispatchFixture(t)
	f.createTask(t, "actual worker execution")
	h := newSchedulerHostFixture(t, f)
	if err := h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	backend, lease := schedulerHostWorker(t, f)
	b := &schedulerExecutionBridge{b: backend}
	engine, _ := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'previous engine output'\n")
	observation, err := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, nil, h.root), b, lease)
	if err != nil {
		t.Fatalf("real worker execution refused: observation=%+v error=%v", observation, err)
	}
	if observation.RunID != lease.Run.RunID || lease.Contract.ExecutionTimeout <= 0 || !observation.Terminal.Confirmed || observation.Terminal.Kind != executor.TerminalReportComplete {
		t.Fatal("worker changed admitted run")
	}
	if err = h.producer(t).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if count, err := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); err != nil || count != 0 {
		t.Fatalf("completed worker did not retire quota: %d %v", count, err)
	}
	var feedbackRaw []byte
	if err = f.store.DB().QueryRow("SELECT receipt FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&feedbackRaw); err != nil {
		t.Fatal(err)
	}
	feedback, err := daemonproto.DecodeSchedulerDispatchFeedbackReceipt(feedbackRaw)
	if err != nil || feedback.Outcome != "complete" || feedback.Binding.RunID != lease.Run.RunID || feedback.Binding.TaskID != lease.TaskID || feedback.WorkerGrant.LeaseGeneration != lease.LeaseGeneration {
		t.Fatalf("native completion receipt lost kind/identity: %+v %v", feedback, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	terminals := 0
	for _, step := range b.order {
		if step == "complete" || step == "escalate" || len(step) > 5 && step[:5] == "fail:" {
			terminals++
		}
	}
	if terminals != 1 || len(b.order) == 0 || b.order[len(b.order)-1] != "complete" {
		t.Fatalf("terminal count=%d trace=%v", terminals, b.order)
	}
}

func (b *schedulerExecutionBridge) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	native, originErr := procidentity.ProcessHostIdentity(ctx)
	if originErr != nil {
		return nil, originErr
	}
	var out daemonproto.WorkerLeaseResult
	if err := b.call(ctx, b.b.handleLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: native, RunContractVersion: hostproto.RunContractVersion}, &out); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	out, err = daemonproto.DecodeWorkerLease(raw)
	if err != nil {
		return nil, err
	}
	lease := out.ToTaskLease()
	return &lease, nil
}
