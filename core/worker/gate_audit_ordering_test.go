package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type auditOrderTrace struct {
	mu  sync.Mutex
	ops []string
}

func (p *auditOrderTrace) add(op string) { p.mu.Lock(); defer p.mu.Unlock(); p.ops = append(p.ops, op) }
func (p *auditOrderTrace) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.ops)
}

type barrierAuditBackend struct {
	wfMockBackend
	trace   *auditOrderTrace
	entered chan executor.GateEvaluationRecord
	release chan error
}

func (b *barrierAuditBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	b.trace.add("audit:" + record.Outcome)
	select {
	case b.entered <- record:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-b.release:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	b.trace.add("ack:" + record.Outcome)
	return b.wfMockBackend.RecordGateEvaluation(ctx, record)
}
func (b *barrierAuditBackend) EnterWorkflowState(context.Context, string, string, string) error {
	b.trace.add("entry")
	return nil
}
func (b *barrierAuditBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	b.trace.add("complete")
	return b.wfMockBackend.Complete(ctx, token, result)
}
func (b *barrierAuditBackend) Fail(ctx context.Context, token, reason string) error {
	b.trace.add("fail")
	return b.wfMockBackend.Fail(ctx, token, reason)
}
func (b *barrierAuditBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	b.trace.add("escalate")
	return b.wfMockBackend.Escalate(ctx, token, event)
}

type auditOrderEngine struct {
	wfMockEngine
	trace *auditOrderTrace
}

func (e *auditOrderEngine) Execute(ctx context.Context, lease executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
	e.trace.add("engine")
	return e.wfMockEngine.Execute(ctx, lease, workspace)
}

type auditOrderProvisioner struct {
	wfMockProvisioner
	trace *auditOrderTrace
}

func (p *auditOrderProvisioner) Cleanup(ctx context.Context, workspace *executor.Workspace) error {
	p.trace.add("cleanup")
	return p.wfMockProvisioner.Cleanup(ctx, workspace)
}

type auditOrderStore struct {
	*cpMockCheckpointStore
	trace *auditOrderTrace
}

func (s *auditOrderStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.trace.add("save")
	return s.cpMockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func (s *auditOrderStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.trace.add("delete")
	return s.cpMockCheckpointStore.DeleteCheckpoint(ctx, id)
}

func TestGateAuditAcknowledgmentOrderingBothRunners(t *testing.T) {
	for _, runner := range []string{"runtime_passed", "runtime_rejected_then_passed", "workflow_work", "workflow_auto"} {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused=%v", runner, refused), func(t *testing.T) {
				t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				trace := &auditOrderTrace{}
				backend := &barrierAuditBackend{trace: trace, entered: make(chan executor.GateEvaluationRecord), release: make(chan error)}
				prov := &auditOrderProvisioner{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}, trace: trace}
				engine := &auditOrderEngine{trace: trace}
				store := &auditOrderStore{cpMockCheckpointStore: newCPMockCheckpointStore(), trace: trace}
				lease := terminalLease()
				lease.Contract.RevisionBudget = 1
				if runner == "workflow_auto" {
					lease.Workflow.ProcessYAML = auditWorkflow(true)
				}
				calls := 0
				gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
					calls++
					trace.add("gate")
					if runner == "runtime_rejected_then_passed" && calls == 1 {
						return &gate.RunResult{}, nil
					}
					return approveResult(names[0]), nil
				}}
				done := make(chan error, 1)
				go func() {
					if runner == "runtime_passed" || runner == "runtime_rejected_then_passed" {
						runtime := executor.NewRunnerRuntime(*lease, prov, engine, gates, backend)
						runtime.SetCheckpointStore(store)
						done <- runtime.Run(ctx)
					} else {
						workflow := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
						workflow.SetCheckpointStore(store)
						done <- workflow.RunWorkflow(ctx, lease)
					}
				}()
				writes := 1
				if runner == "runtime_rejected_then_passed" && !refused {
					writes = 2
				}
				for i := 0; i < writes; i++ {
					var record executor.GateEvaluationRecord
					select {
					case record = <-backend.entered:
					case err := <-done:
						t.Fatalf("runner returned before required audit: %v", err)
					case <-ctx.Done():
						t.Fatal("audit entry timed out")
					}
					ops := trace.snapshot()
					if slices.Contains(ops, "save") || slices.Contains(ops, "complete") || slices.Contains(ops, "fail") || slices.Contains(ops, "escalate") || slices.Contains(ops, "cleanup") {
						t.Fatalf("advanced before audit acknowledgment: %v", ops)
					}
					if runner == "runtime_rejected_then_passed" {
						if stringsCount(ops, "engine") != i+1 || stringsCount(ops, "gate") != i+1 {
							t.Fatalf("engine rerun before rejected audit acknowledgment: %v", ops)
						}
						if record.Passed != (i == 1) {
							t.Errorf("runtime verdict %d: %+v", i, record)
						}
					}
					var err error
					if refused {
						err = errors.New("ack refused")
					}
					backend.release <- err
				}
				var err error
				select {
				case err = <-done:
				case <-ctx.Done():
					t.Fatal("runner completion timed out")
				}
				if refused {
					var recovery *executor.GateEvaluationRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatalf("want recovery, got %v", err)
					}
					for _, op := range trace.snapshot() {
						if op == "save" || op == "delete" || op == "cleanup" || op == "complete" || op == "fail" || op == "escalate" {
							t.Errorf("continued after unacknowledged audit: %v", trace.snapshot())
						}
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					ops := trace.snapshot()
					ack, save, complete := slices.Index(ops, "ack:passed"), slices.Index(ops, "save"), slices.Index(ops, "complete")
					if ack < 0 || complete <= ack || (runner != "workflow_auto" && (save <= ack || complete <= save)) {
						t.Errorf("acknowledgment ordering = %v", ops)
					}
				}
			})
		}
	}
}
func stringsCount(ops []string, want string) int {
	n := 0
	for _, op := range ops {
		if op == want {
			n++
		}
	}
	return n
}

type secondAuditFailureBackend struct {
	*characterizationAuditBackend
	cp        *cpMockCheckpointStore
	before    []byte
	failure   error
	uncertain bool
	calls     int
}

func (b *secondAuditFailureBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	b.calls++
	if b.calls == 2 {
		var err error
		b.before, err = json.Marshal(b.cp.get(record.TaskID))
		if err != nil {
			return err
		}
		b.writeErr = b.failure
		b.commitBeforeError = b.uncertain
	}
	return b.characterizationAuditBackend.RecordGateEvaluation(ctx, record)
}

func TestGateAuditRecoveryBothRunners(t *testing.T) {
	for _, runner := range []string{"runtime", "workflow_work", "workflow_auto"} {
		for _, delivery := range []string{"refused", "uncertain", "wrapped_progress"} {
			t.Run(runner+"/"+delivery, func(t *testing.T) {
				t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
				cp := newCPMockCheckpointStore()
				backend := &secondAuditFailureBackend{characterizationAuditBackend: &characterizationAuditBackend{auditRecoveryBackend: &auditRecoveryBackend{claim: "owner"}}, cp: cp, failure: errors.New("second audit refused"), uncertain: delivery == "uncertain"}
				if delivery == "wrapped_progress" {
					backend.failure = &executor.ProgressReportError{Err: backend.failure}
				}
				lease := terminalLease()
				lease.Contract.RevisionBudget = 1
				lease.Workflow.ProcessYAML = unavailableProcess + " - transition: {from: working, to: checked}\n   gate: second_check\n"
				if runner == "workflow_auto" {
					lease.Workflow.ProcessYAML = `process: {name: second-audit}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: bridge}
 - {name: inspect}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [bridge]}
 - {from: bridge, to: [inspect]}
 - {from: inspect, to: [done]}
gate_bindings:
 - transition: {from: working, to: bridge}
   gate: first_check
 - transition: {from: inspect, to: done}
   gate: second_check
   auto: true
`
				}
				prov := &wfMockProvisioner{rootDir: t.TempDir()}
				engine := &wfMockEngine{}
				old := terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.rootDir)
				cp.checkpoints[lease.TaskID] = &old
				calls := 0
				gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
					calls++
					backend.atGateState = backend.state
					backend.atGateEntries = backend.entries
					return &gate.RunResult{Accepted: runner != "runtime" || calls > 1}, nil
				}}
				var err error
				var workflow *WorkflowRunner
				if runner == "runtime" {
					runtime := executor.NewRunnerRuntime(*lease, prov, engine, gates, backend)
					runtime.SetCheckpointStore(cp)
					err = runtime.Run(context.Background())
				} else {
					workflow = NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
					workflow.SetCheckpointStore(cp)
					workflow.completion = &workflowCompletion{}
					workflow.workspaceRecovery = executor.NewWorkspaceRecoveryState(true)
					workflow.finalizer = workflow.newFinalizer(context.Background(), lease)
					err = workflow.runWorkflow(context.Background(), lease)
				}
				var recovery *executor.GateEvaluationRecoveryError
				if !errors.As(err, &recovery) || !errors.Is(err, backend.failure) {
					t.Fatalf("lost audit recovery: %v", err)
				}
				after, marshalErr := json.Marshal(cp.get(lease.TaskID))
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				if !reflect.DeepEqual(after, backend.before) || cp.deleteCount != 0 {
					t.Errorf("checkpoint changed: before=%s after=%s deletes=%d", backend.before, after, cp.deleteCount)
				}
				if backend.calls != 2 || calls != 2 || prov.cleanedUp != 0 || len(backend.completeCalls)+len(backend.failCalls)+len(backend.escalateCalls) != 0 {
					t.Errorf("continued after second audit refusal: calls=%d gates=%d cleanup=%d", backend.calls, calls, prov.cleanedUp)
				}
				if backend.state != backend.atGateState || backend.entries != backend.atGateEntries {
					t.Error("advanced after second audit refusal")
				}
				if workflow != nil && workflow.completion.gateEvaluations != 1 {
					t.Errorf("audit count advanced without acknowledgment: %d", workflow.completion.gateEvaluations)
				}
				want := 1
				if delivery == "uncertain" {
					want = 2
				}
				if len(backend.records) != want {
					t.Errorf("durable rows=%d want %d", len(backend.records), want)
				}
			})
		}
	}
}
