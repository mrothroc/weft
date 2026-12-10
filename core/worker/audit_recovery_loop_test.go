package worker

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
)

const auditRecoveryProcess = `process: {name: audit-recovery}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [done]}
gate_bindings:
 - transition: {from: working, to: done}
   gate: initial_check
 - transition: {from: working, to: done}
   gate: remote_check
   on_unavailable: %s
 - transition: {from: working, to: done}
   gate: next_check
`

type auditLoopStore struct {
	mu   sync.Mutex
	rows map[string]executor.GateCheckpoint
}

func (s *auditLoopStore) SaveCheckpoint(_ context.Context, cp executor.GateCheckpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[cp.TaskID] = cp
	return nil
}
func (s *auditLoopStore) LoadCheckpoint(_ context.Context, id string) (*executor.GateCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	return &cp, nil
}
func (s *auditLoopStore) DeleteCheckpoint(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.rows, id)
	return nil
}
func (s *auditLoopStore) ListCheckpoints(context.Context) ([]executor.GateCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rows []executor.GateCheckpoint
	for _, cp := range s.rows {
		rows = append(rows, cp)
	}
	return rows, nil
}

type auditLoopProvider struct {
	mu    sync.Mutex
	roots map[string]string
	clean map[string]int
}

func (p *auditLoopProvider) Provision(_ context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.roots[opts.TaskID], TaskID: opts.TaskID}, nil
}
func (p *auditLoopProvider) Cleanup(_ context.Context, ws *executor.Workspace) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clean[ws.TaskID]++
	return nil
}

type auditLoopBackend struct {
	mu                                           sync.Mutex
	leases                                       []*executor.TaskLease
	kind                                         string
	reason                                       executor.LeaseLossReason
	refused                                      chan struct{}
	replacement                                  chan struct{}
	replacementEngine                            chan struct{}
	finished                                     chan struct{}
	handle                                       *LeaseHandle
	before                                       *executor.GateCheckpoint
	store                                        *auditLoopStore
	rejected, committed, after, cleanup, engines int
	gates                                        []string
	healthyComplete, healthyFailure              int
	lastState                                    string
	atState                                      string
}

func (b *auditLoopBackend) LeaseTask(context.Context) (*executor.TaskLease, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.leases) == 0 {
		select {
		case <-b.finished:
		default:
			close(b.finished)
		}
		return nil, executor.ErrNoTasks
	}
	lease := b.leases[0]
	b.leases = b.leases[1:]
	if lease.TaskID == "item-b" {
		close(b.replacement)
	}
	return lease, nil
}
func (b *auditLoopBackend) effect(token string) {
	if token == "token-a" && b.rejected > 0 {
		b.after++
	}
}
func (b *auditLoopBackend) AckTask(_ context.Context, token string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.effect(token)
	return nil
}
func (b *auditLoopBackend) Progress(_ context.Context, token string, _ int, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.effect(token)
	return nil
}
func (b *auditLoopBackend) ReportOutput(_ context.Context, token, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.effect(token)
	return nil
}
func (b *auditLoopBackend) EnterWorkflowState(_ context.Context, token, _, state string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.effect(token)
	if token == "token-a" {
		b.lastState = state
	}
	return nil
}
func (b *auditLoopBackend) Complete(_ context.Context, token string, _ executor.RunResult) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if token == "token-b" {
		b.healthyComplete++
	}
	b.effect(token)
	return nil
}
func (b *auditLoopBackend) Fail(_ context.Context, token, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if token == "token-b" {
		b.healthyFailure++
	}
	b.effect(token)
	return nil
}
func (b *auditLoopBackend) Escalate(_ context.Context, token string, _ executor.EscalationEvent) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if token == "token-b" {
		b.healthyFailure++
	}
	b.effect(token)
	return nil
}

func auditLossForBinding(binding executor.LeaseBinding, reason executor.LeaseLossReason) error {
	return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: reason}}
}
func (b *auditLoopBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if record.TaskID != "item-a" || record.GateName != "remote_check" {
		token := "token-b"
		if record.TaskID == "item-a" {
			token = "token-a"
		}
		b.effect(token)
		return nil
	}
	b.rejected++
	b.handle, _ = ctx.Value(leaseHandleKey{}).(*LeaseHandle)
	b.before, _ = b.store.LoadCheckpoint(ctx, record.TaskID)
	b.atState = b.lastState
	close(b.refused)
	binding, _ := executor.LeaseBindingFromContext(ctx)
	switch b.kind {
	case "loss":
		return auditLossForBinding(binding, b.reason)
	case "recovery_wrapper":
		return &executor.GateEvaluationRecoveryError{Err: errors.New("audit store unavailable")}
	case "internal":
		return &transport.ProtocolError{Code: "INTERNAL", Message: "gate evaluation owner mismatch: forbidden"}
	case "unconfirmed":
		b.committed++
		return errors.New("audit acknowledgment lost")
	case "acknowledged":
		b.rejected--
		return nil
	default:
		return errors.New("audit store unavailable")
	}
}
func (b *auditLoopBackend) ReportLeaseLoss(ctx context.Context, loss executor.LeaseLoss) error {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.ExecutionID != loss.ExecutionID || binding.TaskID != loss.TaskID || binding.Lease != loss.Lease {
		return errors.New("cleanup lost binding")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleanup++
	return nil
}

type auditLoopEngine struct{ b *auditLoopBackend }

func (e auditLoopEngine) Execute(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	if lease.TaskID == "item-a" {
		e.b.engines++
	} else {
		close(e.b.replacementEngine)
	}
	return gate.StageOutput{Data: "evidence"}, nil
}

func runAuditRecoveryLoop(t *testing.T, kind, policy string, reason executor.LeaseLossReason) {
	t.Helper()
	logs := auditLogs(t)
	store := &auditLoopStore{rows: make(map[string]executor.GateCheckpoint)}
	b := &auditLoopBackend{kind: kind, reason: reason, store: store, refused: make(chan struct{}), replacement: make(chan struct{}), replacementEngine: make(chan struct{}), finished: make(chan struct{})}
	for _, name := range []string{"a", "b"} {
		yaml := fmt.Sprintf(auditRecoveryProcess, policy)
		if name == "b" {
			yaml = terminalProcess
		}
		b.leases = append(b.leases, &executor.TaskLease{Run: fixtureRun("token-"+name, "1"), LeaseGeneration: "1", LeaseTimeout: time.Minute, TaskID: "item-" + name, ExecutionID: "execution-" + name, LeaseToken: "token-" + name, RequiredEngine: "engine", TaskSpec: []byte("{}"), Contract: executor.TaskContract{Model: "model"}, Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}})
	}
	provider := &auditLoopProvider{roots: map[string]string{"item-a": t.TempDir(), "item-b": t.TempDir()}, clean: make(map[string]int)}
	gates := &wfMockGateRunner{fn: func(ctx context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		binding, _ := executor.LeaseBindingFromContext(ctx)
		if binding.TaskID == "item-a" {
			b.mu.Lock()
			b.gates = append(b.gates, names...)
			b.mu.Unlock()
			if names[0] == "remote_check" {
				return nil, &gate.EvaluationError{Reason: "provider_unavailable"}
			}
		}
		return approveResult(names[0]), nil
	}}
	loop := newTestWorkerLoop(b, b, nil, func(string) (executor.RuntimeEngine, error) { return auditLoopEngine{b}, nil }, provider, gates, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	loop.SetCheckpointStore(store)
	var eventMu sync.Mutex
	var events []executor.LeaseLoss
	loop.SetLeaseLossObserver(func(loss executor.LeaseLoss, state string) {
		if state == "cleanup_pending" {
			eventMu.Lock()
			events = append(events, loss)
			eventMu.Unlock()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	drained := false
	go func() { done <- loop.Run(ctx) }()
	t.Cleanup(func() {
		if drained {
			return
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(6 * time.Second):
			t.Error("audit loop did not drain")
		}
	})
	select {
	case <-b.refused:
	case <-time.After(5 * time.Second):
		t.Fatal("unavailable audit path not reached")
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	select {
	case <-b.replacement:
	case <-deadline.C:
		t.Fatal("worker did not lease again within 5s after refused audit")
	}
	select {
	case <-b.replacementEngine:
	case <-deadline.C:
		t.Fatal("replacement did not execute within 5s after refused audit")
	}
	select {
	case <-b.finished:
	case <-time.After(5 * time.Second):
		t.Fatal("healthy replacement did not return permit")
	}
	// Drain task boundaries before inspecting logs, evidence and counters.
	cancel()
	select {
	case err := <-done:
		drained = true
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("audit loop did not drain")
	}
	b.mu.Lock()
	handle, before, after, rejected, committed, engines, state, atState, cleanup := b.handle, b.before, b.after, b.rejected, b.committed, b.engines, b.lastState, b.atState, b.cleanup
	healthyComplete, healthyFailure := b.healthyComplete, b.healthyFailure
	actualGates := append([]string(nil), b.gates...)
	b.mu.Unlock()
	if healthyComplete != 1 || healthyFailure != 0 {
		t.Fatalf("healthy replacement did not complete: complete=%d failure=%d", healthyComplete, healthyFailure)
	}
	if kind == "acknowledged" {
		if !reflect.DeepEqual(actualGates, []string{"initial_check", "remote_check", "next_check"}) || rejected != 0 {
			t.Fatal("acknowledged audit did not permit disposition")
		}
		return
	}
	if handle == nil || before == nil || len(before.PassedGates) != 1 {
		t.Fatal("refusal lacked captured handle or acknowledged checkpoint")
	}
	current, err := store.LoadCheckpoint(context.Background(), "item-a")
	if err != nil || !reflect.DeepEqual(current, before) {
		t.Fatal("audit recovery advanced or wrote after refusal: acknowledged checkpoint changed")
	}
	provider.mu.Lock()
	cleaned := provider.clean["item-a"]
	provider.mu.Unlock()
	if after != 0 || rejected != 1 || engines != 1 || state != atState || cleaned != 0 || !reflect.DeepEqual(actualGates, []string{"initial_check", "remote_check"}) {
		t.Fatalf("audit recovery advanced or wrote after refusal: after=%d rejected=%d engines=%d state=%s/%s cleanup=%d gates=%v", after, rejected, engines, state, atState, cleaned, actualGates)
	}
	eventMu.Lock()
	losses := append([]executor.LeaseLoss(nil), events...)
	eventMu.Unlock()
	if kind == "loss" {
		var lost *executor.LeaseLostError
		if !errors.As(handle.LossError(), &lost) || lost.Loss.Reason != reason || len(losses) != 1 || losses[0].ExecutionID != handle.Binding().ExecutionID || cleanup != 1 {
			t.Fatal("structured audit refusal did not revoke captured lease")
		}
		if !errors.Is(context.Cause(handle.Context()), executor.ErrLeaseLost) {
			t.Fatal("loss did not cancel captured execution")
		}
		source := guardTaskSource(b, handle)
		token := handle.Binding().Lease.Token
		calls := []func() error{
			func() error { return source.Progress(context.Background(), token, 99, "late") },
			func() error { return source.Complete(context.Background(), token, executor.RunResult{}) },
			func() error { return source.Fail(context.Background(), token, "late") },
			func() error { return source.Escalate(context.Background(), token, executor.EscalationEvent{}) },
			func() error { return source.AckTask(context.Background(), token) },
			func() error {
				return source.(executor.OutputReporter).ReportOutput(context.Background(), token, "late")
			},
			func() error {
				return source.(executor.WorkflowStateReporter).EnterWorkflowState(context.Background(), token, "working", "done")
			},
			func() error {
				return source.(executor.GateEvaluationRecorder).RecordGateEvaluation(context.Background(), executor.GateEvaluationRecord{TaskID: "item-a", GateName: "late"})
			},
		}
		for _, call := range calls {
			if !errors.Is(call(), executor.ErrLeaseLost) {
				t.Fatal("detached effect escaped lost guard")
			}
		}
		b.mu.Lock()
		late := b.after
		b.mu.Unlock()
		if late != 0 {
			t.Fatal("detached effect reached reporter after loss")
		}
		revocations := auditLogRecords(t, logs, "worker lease revoked")
		if len(revocations) != 1 || revocations[0]["task_id"] != "item-a" || revocations[0]["reason"] != string(reason) {
			t.Fatal("revocation WARN missing captured identity/reason")
		}
	} else if handle.LossError() != nil || len(losses) != 0 || cleanup != 0 {
		t.Fatal("non-loss recovery revoked execution")
	}
	if kind == "unconfirmed" && committed != 1 {
		t.Fatal("unconfirmed audit was replayed or lost")
	}
	record := assertAuditLog(t, logs, "item-a", "gate evaluation audit")
	if kind == "loss" && record["loss_reason"] != string(reason) {
		t.Fatal("audit WARN missing structured loss reason")
	}
}

func TestWorkerAuditRecoveryReleasesSlot(t *testing.T) {
	runAuditRecoveryLoop(t, "loss", "pass", executor.LeaseLossOwnerMismatch)
}
func TestWorkerAuditRecoveryLeaseLoss(t *testing.T) {
	for _, policy := range []string{"pass", "fail", "escalate"} {
		for _, reason := range []executor.LeaseLossReason{executor.LeaseLossOwnerMismatch, executor.LeaseLossExpired, executor.LeaseLossNotFound} {
			t.Run(policy+"/"+string(reason), func(t *testing.T) { runAuditRecoveryLoop(t, "loss", policy, reason) })
		}
	}
}
func TestWorkerAuditRecoveryNonLoss(t *testing.T) {
	for _, kind := range []string{"store", "internal", "unconfirmed", "recovery_wrapper"} {
		t.Run(kind, func(t *testing.T) { runAuditRecoveryLoop(t, kind, "pass", "") })
	}
}
func TestWorkerAuditRecoveryAcknowledged(t *testing.T) {
	runAuditRecoveryLoop(t, "acknowledged", "pass", "")
}
