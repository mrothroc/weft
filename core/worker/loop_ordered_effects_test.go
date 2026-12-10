//go:build unix

package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// Record physical provider calls, including their acknowledgment boundaries.
// Expectations use this trace, independently of runner phase/state counters.
type poolEffectBackend struct {
	trace                                       auditOrderTrace
	mu                                          sync.Mutex
	lease                                       *executor.TaskLease
	polled                                      chan struct{}
	pollOnce                                    sync.Once
	results                                     []executor.RunResult
	records                                     []executor.GateEvaluationRecord
	auditErr, terminalErr, progressErr, lockErr error
	failReason                                  string
	escalation                                  *executor.EscalationEvent
}

func (b *poolEffectBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.lease != nil {
		lease := b.lease
		b.lease = nil
		b.trace.add("acquire")
		return lease, nil
	}
	b.pollOnce.Do(func() { close(b.polled) })
	return nil, executor.ErrNoTasks
}
func (b *poolEffectBackend) Register(context.Context, WorkerIdentity) (RegisterResponse, error) {
	b.trace.add("register")
	return RegisterResponse{Accepted: true, HeartbeatInterval: 30 * time.Second}, nil
}
func (*poolEffectBackend) Heartbeat(context.Context) (HeartbeatResponse, error) {
	return HeartbeatResponse{OK: true}, nil
}
func (*poolEffectBackend) Close() error { return nil }
func (b *poolEffectBackend) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.Lease != ref || binding.Run.Lease != ref {
		return LeaseRenewal{}, errors.New("renewal lost captured run binding")
	}
	b.trace.add("renew:ack")
	now := time.Now().UTC()
	return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(5 * time.Minute)}, nil
}
func (b *poolEffectBackend) DeclineLease(context.Context, executor.LeaseRef) error {
	b.trace.add("decline")
	return nil
}
func (b *poolEffectBackend) LockTask(context.Context, string, string) error {
	b.trace.add("lock")
	return b.lockErr
}
func (b *poolEffectBackend) UnlockTask(ctx context.Context, _, _ string) error {
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 5*time.Second {
		return errors.New("unlock lacks bounded deadline")
	}
	b.trace.add("unlock")
	return nil
}
func (b *poolEffectBackend) AckTask(context.Context, string) error { b.trace.add("ack"); return nil }
func (b *poolEffectBackend) Progress(_ context.Context, _ string, pct int, _ string) error {
	b.trace.add(fmt.Sprintf("progress:%d", pct))
	return b.progressErr
}
func (b *poolEffectBackend) EnterWorkflowState(_ context.Context, _, _, state string) error {
	b.trace.add("state:" + state)
	return nil
}
func (b *poolEffectBackend) RecordGateEvaluation(_ context.Context, r executor.GateEvaluationRecord) error {
	b.trace.add("audit:" + r.Outcome)
	if b.auditErr != nil {
		return b.auditErr
	}
	b.mu.Lock()
	b.records = append(b.records, r)
	b.mu.Unlock()
	b.trace.add("audit:ack")
	return nil
}
func (b *poolEffectBackend) Complete(_ context.Context, _ string, r executor.RunResult) error {
	b.trace.add("complete")
	if b.terminalErr != nil {
		return b.terminalErr
	}
	b.mu.Lock()
	b.results = append(b.results, r)
	b.mu.Unlock()
	b.trace.add("terminal:ack")
	return nil
}
func (b *poolEffectBackend) Fail(_ context.Context, _ string, reason string) error {
	b.mu.Lock()
	b.failReason = reason
	b.mu.Unlock()
	b.trace.add("fail")
	if b.terminalErr == nil {
		b.trace.add("terminal:ack")
	}
	return b.terminalErr
}
func (b *poolEffectBackend) Escalate(_ context.Context, _ string, event executor.EscalationEvent) error {
	b.mu.Lock()
	b.escalation = &event
	b.mu.Unlock()
	b.trace.add("escalate")
	if b.terminalErr == nil {
		b.trace.add("terminal:ack")
	}
	return b.terminalErr
}

type poolEffectProvisioner struct {
	trace *auditOrderTrace
	root  string
	err   error
}

func (p poolEffectProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.trace.add("provision")
	return &executor.Workspace{ID: "pool-fixture", RootDir: p.root}, p.err
}
func (p poolEffectProvisioner) Cleanup(context.Context, *executor.Workspace) error {
	p.trace.add("cleanup")
	return nil
}

type poolEffectEngine struct {
	trace *auditOrderTrace
	err   error
}

func (e poolEffectEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	e.trace.add("engine")
	return gate.StageOutput{Data: "evidence"}, e.err
}

type poolEffectStore struct {
	*cpMockCheckpointStore
	trace *auditOrderTrace
}

func (s poolEffectStore) SaveCheckpoint(ctx context.Context, cp executor.GateCheckpoint) error {
	s.trace.add("save")
	return s.cpMockCheckpointStore.SaveCheckpoint(ctx, cp)
}
func (s poolEffectStore) DeleteCheckpoint(ctx context.Context, id string) error {
	s.trace.add("delete")
	return s.cpMockCheckpointStore.DeleteCheckpoint(ctx, id)
}

const poolEffectWorkflow = `process: {name: pool-fixture}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [delivered]}
gates:
 inspect: {}
gate_bindings:
 - transition: {from: working, to: delivered}
   gate: inspect
`

func runPoolEffects(t *testing.T, b *poolEffectBackend, p executor.Provisioner, e executor.RuntimeEngine, g executor.GateRunnerIface, configure ...func(*WorkerLoop)) *WorkerLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	loop := NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) { b.trace.add("factory"); return e, nil }, p, g, WorkerIdentity{WorkerID: "pool-worker"}, 1, time.Millisecond, time.Millisecond)
	loop.SetTaskLocker(b)
	loop.SetCheckpointStore(poolEffectStore{newCPMockCheckpointStore(), &b.trace})
	for _, configure := range configure {
		configure(loop)
	}
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	select {
	case <-b.polled:
	case err := <-done:
		t.Fatalf("worker stopped before returning its slot/polling again: %v", err)
	case <-time.After(10 * time.Second):
		cancel()
		<-done
		t.Fatal("worker failed to return its slot/poll again")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker failed to join execution")
	}
	if len(loop.snapshotHandles()) != 0 || len(loop.sem) != 0 {
		t.Fatal("execution failed to retire or permit remained held")
	}
	return loop
}

func effectBefore(t *testing.T, ops []string, a, b string) {
	t.Helper()
	x, y := slices.Index(ops, a), slices.Index(ops, b)
	if x < 0 || y <= x {
		t.Fatalf("ordered effects: %s must precede %s; trace=%v", a, b, ops)
	}
}

func TestWorkerLoopOrderedEffects(t *testing.T) {
	for _, branch := range []string{"workflow", "flat"} {
		for _, outcome := range []string{"complete", "audit_refused", "terminal_refused", "partial_provision", "lock_refused", "engine_failed", "revision", "progress_refused", "progress_unavailable", "unknown_state"} {
			if branch == "flat" && (outcome == "progress_refused" || outcome == "progress_unavailable" || outcome == "unknown_state") {
				continue
			}
			t.Run(branch+"/"+outcome, func(t *testing.T) {
				t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
				lease := &executor.TaskLease{Run: fixtureRun("pool-token", "1"), TaskID: "pool-task", ExecutionID: "pool-execution", LeaseToken: "pool-token", LeaseGeneration: "1", LeaseTimeout: 5 * time.Minute, RequiredEngine: "fixture", TaskSpec: []byte(`{}`), Contract: executor.TaskContract{GateNames: []string{"inspect"}, RevisionBudget: 1}}
				if branch == "workflow" {
					lease.Workflow = &executor.WorkflowSpec{ProcessYAML: poolEffectWorkflow}
				}
				b := &poolEffectBackend{lease: lease, polled: make(chan struct{})}
				p := poolEffectProvisioner{trace: &b.trace, root: t.TempDir()}
				engine := poolEffectEngine{trace: &b.trace}
				switch outcome {
				case "audit_refused":
					b.auditErr = errors.New("audit refused")
				case "terminal_refused":
					b.terminalErr = errors.New("terminal refused")
				case "partial_provision":
					p.err = errors.New("partial provision refused")
				case "lock_refused":
					b.lockErr = errors.New("completion lock refused")
				case "engine_failed":
					engine.err = errors.New("engine failed")
				case "progress_refused":
					b.progressErr = &progressMarker{outcome: "refused"}
				case "progress_unavailable":
					b.progressErr = &progressMarker{outcome: "unavailable"}
				case "unknown_state":
					lease.Workflow.StartState = "absent"
				}
				calls := 0
				gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
					b.trace.add("gate")
					calls++
					if outcome == "revision" && calls == 1 {
						return workflowContractReject(names[0]), nil
					}
					return approveResult(names[0]), nil
				}}
				runPoolEffects(t, b, p, engine, gates)
				ops := b.trace.snapshot()
				t.Logf("physical trace: %v", ops)
				if outcome == "complete" {
					want := []string{"register", "acquire", "renew:ack", "lock", "factory", "ack", "provision", "engine", "gate", "audit:passed", "audit:ack", "save", "complete", "terminal:ack", "delete", "cleanup", "unlock"}
					if branch == "workflow" {
						want = []string{"register", "acquire", "renew:ack", "lock", "provision", "factory", "state:working", "progress:10", "engine", "gate", "audit:passed", "audit:ack", "save", "state:delivered", "progress:20", "complete", "terminal:ack", "delete", "cleanup", "unlock"}
					}
					if !slices.Equal(ops, want) {
						t.Fatalf("ordered effects: full trace=%v want=%v", ops, want)
					}
				}
				effectBefore(t, ops, "acquire", "renew:ack")
				effectBefore(t, ops, "renew:ack", "lock")
				reports := stringsCount(ops, "complete") + stringsCount(ops, "fail") + stringsCount(ops, "escalate")
				if outcome == "lock_refused" {
					if reports != 0 || slices.Contains(ops, "factory") || slices.Contains(ops, "provision") || slices.Contains(ops, "unlock") {
						t.Fatalf("lock refusal admitted work: %v", ops)
					}
					if !slices.Contains(ops, "decline") {
						t.Fatal("lock refusal did not decline grant")
					}
					return
				}
				effectBefore(t, ops, "lock", "provision")
				if branch == "flat" {
					effectBefore(t, ops, "lock", "factory")
					effectBefore(t, ops, "factory", "ack")
					effectBefore(t, ops, "ack", "provision")
				} else if outcome != "partial_provision" && outcome != "unknown_state" {
					effectBefore(t, ops, "provision", "factory")
				}
				if outcome == "audit_refused" {
					if reports != 0 || slices.Contains(ops, "save") || slices.Contains(ops, "delete") || slices.Contains(ops, "cleanup") {
						t.Fatalf("advanced before audit acknowledgment: %v", ops)
					}
					effectBefore(t, ops, "engine", "gate")
					effectBefore(t, ops, "gate", "audit:passed")
					return
				}
				if outcome == "terminal_refused" {
					if reports != 1 || stringsCount(ops, "complete") != 1 || slices.Contains(ops, "delete") || slices.Contains(ops, "cleanup") {
						t.Fatalf("terminal refusal admitted destructive effects: %v", ops)
					}
					effectBefore(t, ops, "audit:ack", "save")
					effectBefore(t, ops, "save", "complete")
					return
				}
				if reports != 1 {
					t.Fatalf("expected exactly one terminal report, got %d: %v", reports, ops)
				}
				effectBefore(t, ops, "terminal:ack", "delete")
				effectBefore(t, ops, "delete", "cleanup")
				effectBefore(t, ops, "cleanup", "unlock")
				if outcome == "complete" || outcome == "revision" {
					effectBefore(t, ops, "provision", "engine")
					effectBefore(t, ops, "engine", "gate")
					effectBefore(t, ops, "gate", "audit:ack")
					effectBefore(t, ops, "audit:ack", "save")
					effectBefore(t, ops, "save", "complete")
					want := 1
					if outcome == "revision" {
						want = 2
					}
					if stringsCount(ops, "engine") != want || stringsCount(ops, "audit:ack") != want {
						t.Fatalf("revision effects=%v want executions/audits=%d", ops, want)
					}
					if outcome == "revision" {
						first := slices.Index(ops, "audit:ack")
						second := slices.Index(ops[first+1:], "engine")
						if second < 0 {
							t.Fatalf("rerun omitted after rejection acknowledgment: %v", ops)
						}
					}
				} else if stringsCount(ops, "engine") != 0 && outcome != "engine_failed" {
					t.Fatalf("refused pre-execution boundary admitted engine: %v", ops)
				}
			})
		}
	}
}
