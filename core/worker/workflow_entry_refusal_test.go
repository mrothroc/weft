//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type entryRefusalBackend struct {
	poolEffectBackend
	refuseState string
	drains      []executor.DrainEvidence
	drainPolicy executor.ProcessDrainPolicy
}

func (b *entryRefusalBackend) ProcessDrainPolicy() executor.ProcessDrainPolicy {
	return b.drainPolicy
}

func (b *entryRefusalBackend) EnterWorkflowState(ctx context.Context, token, from, state string) error {
	if err := b.poolEffectBackend.EnterWorkflowState(ctx, token, from, state); err != nil {
		return err
	}
	if token == "token-a" && state == b.refuseState {
		return &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: errors.New("fixture refused state entry")}
	}
	return nil
}

func (b *entryRefusalBackend) FailWithDrain(ctx context.Context, token, reason string, drain executor.DrainEvidence) error {
	b.drains = append(b.drains, drain)
	return b.Fail(ctx, token, reason)
}

func (b *entryRefusalBackend) EscalateWithDrain(ctx context.Context, token string, event executor.EscalationEvent, drain executor.DrainEvidence) error {
	b.drains = append(b.drains, drain)
	return b.Escalate(ctx, token, event)
}

type entryRefusalWorkspace struct {
	wfMockProvisioner
	dispositions []string
}

func (p *entryRefusalWorkspace) RecordWorkspaceDisposition(_ context.Context, _ *executor.Workspace, value string) error {
	p.dispositions = append(p.dispositions, value)
	return nil
}

const entryRefusalWorkflow = `
process: {name: pipeline}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checking}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checking]}
 - {from: checking, to: [checked]}
`

func runPoolStateRefusal(t *testing.T, state string, wantLaunches int, oldProvider bool) (*WorkerLoop, *entryRefusalBackend, *entryRefusalWorkspace, error) {
	t.Helper()
	first := terminalLease()
	first.Workflow.ProcessYAML = entryRefusalWorkflow
	first.Contract.GateNames = nil
	next := terminalLease()
	next.TaskID = "task-b"
	next.LeaseToken = "token-b"
	next.Run = fixtureRun(next.LeaseToken, next.LeaseGeneration)
	backend := &entryRefusalBackend{
		poolEffectBackend: poolEffectBackend{lease: next, polled: make(chan struct{})},
		refuseState:       state,
		drainPolicy:       executor.ProcessDrainPolicy{Provider: "fixture", HoldsUnknown: true, AcceptsNoEngineLaunch: !oldProvider},
	}
	provider := &entryRefusalWorkspace{wfMockProvisioner: wfMockProvisioner{rootDir: t.TempDir()}}
	launches := 0
	engine := workerRuntimeEngineFunc(func(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		if lease.LeaseToken != first.LeaseToken {
			return gate.StageOutput{}, nil
		}
		launches++
		// Exercise the run-local collector with an observed leader and an
		// unproven join census, without depending on the OS process table.
		drain := executor.AttemptDrainFromContext(ctx)
		const nonce = "fixture-launch"
		if err := drain.Register(ctx, nonce); err != nil {
			return gate.StageOutput{}, err
		}
		leader := execproc.ProcessIdentity{PID: 101, Group: 101, Birth: "fixture-birth", Nonce: nonce}
		err := drain.Finished(ctx, execproc.ProcessEvidence{Nonce: nonce, Leader: leader, Owned: []execproc.ProcessIdentity{leader}, Joined: true})
		return gate.StageOutput{}, err
	})
	loop := newTestWorkerLoop(backend, backend, nil, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	runErr := runRefusedAcquisition(t, loop, first, backend)
	if launches != wantLaunches || provider.provisioned != 1 {
		t.Fatalf("launches=%d provisioned=%d", launches, provider.provisioned)
	}
	return loop, backend, provider, runErr
}

func runRefusedAcquisition(t *testing.T, loop *WorkerLoop, first *executor.TaskLease, backend *entryRefusalBackend) error {
	t.Helper()
	state := backend.refuseState
	// Take the one pool slot and run the first acquisition to retirement
	// synchronously. This makes a stranded slot directly observable.
	loop.sem <- struct{}{}
	lease, handle, err := loop.captureExecution(t.Context(), first, func() { <-loop.sem })
	if err != nil {
		t.Fatal(err)
	}
	runErr := loop.runTask(handle.Context(), lease)
	loop.retireExecution(handle)

	var refusal *executor.ProgressReportError
	trace := backend.trace.snapshot()
	var failures int
	for _, effect := range trace {
		if effect == "fail" {
			failures++
		}
	}
	if !errors.As(runErr, &refusal) || refusal.Outcome != executor.ProgressReportRefused ||
		!strings.Contains(runErr.Error(), "workflow_state "+`"`+state+`"`) ||
		slices.Contains(trace, "complete") || slices.Contains(trace, "escalate") || len(backend.drains) != 1 ||
		failures != 1 || !slices.Contains(trace, "terminal:ack") {
		t.Fatalf("fixture missed the acknowledged Fail after state refusal: reports=%d trace=%v err=%v",
			failures, trace, runErr)
	}
	return runErr
}

func TestPoolEntryRefusalSettlesEmptyDrainAndRecordsDisposition(t *testing.T) {
	loop, backend, provider, runErr := runPoolStateRefusal(t, "working", 0, false)
	t.Run("workspace_disposition", func(t *testing.T) {
		var recovery *executor.GateEvaluationRecoveryError
		if !slices.Contains(provider.dispositions, executor.WorktreeCleanupReady) || errors.As(runErr, &recovery) {
			t.Errorf("first refusal did not record its workspace disposition: writes=%v err=%v", provider.dispositions, runErr)
		}
	})
	t.Run("drain_and_next_lease", func(t *testing.T) {
		drain := backend.drains[0]
		if occupied := len(loop.sem); drain.State != "proven_drained" || drain.Reason != executor.DrainReasonNoEngineLaunch || drain.Evidence == nil || len(drain.Evidence) != 0 || occupied != 0 {
			t.Fatalf("first refusal stranded the worker before its next lease: drain.state=%s drain.reason=%s evidence=%d occupied_slots=%d",
				drain.State, drain.Reason, len(drain.Evidence), occupied)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- loop.Run(ctx) }()
		select {
		case <-backend.polled:
		case <-ctx.Done():
			t.Error("worker did not reach the end of its queue")
		}
		cancel()
		if err := <-done; err != nil || !slices.Contains(backend.trace.snapshot(), "complete") {
			t.Fatalf("worker did not finish the next queued task: trace=%v err=%v", backend.trace.snapshot(), err)
		}
	})
}

func TestPoolStateRefusalAfterLaunchRetainsUnknownDrainHold(t *testing.T) {
	loop, backend, provider, _ := runPoolStateRefusal(t, "checking", 1, false)
	drain := backend.drains[0]
	if drain.State != "unknown" || drain.Reason != "process_drain_unconfirmed" || len(drain.Evidence) != 1 ||
		drain.Evidence[0].Leader.PID != 101 || drain.Evidence[0].DrainKnown || len(loop.sem) != 1 ||
		backend.lease == nil || provider.cleanedUp != 0 {
		t.Fatalf("post-launch refusal lost its hold or retained process/workspace evidence: drain=%+v occupied_slots=%d cleanup=%d", drain, len(loop.sem), provider.cleanedUp)
	}
}

func TestPoolEntryRefusalOlderProviderKeepsUnknownDrainAndPermit(t *testing.T) {
	loop, backend, provider, _ := runPoolStateRefusal(t, "working", 0, true)
	d := backend.drains[0]
	raw, err := json.Marshal(daemonproto.ProcessDrain{State: d.State, Evidence: d.Evidence, Reason: d.Reason})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := daemonproto.DecodeProcessDrain(raw)
	if err != nil || wire.State != "unknown" || wire.Reason != "process_drain_unconfirmed" || len(wire.Evidence) != 0 {
		t.Fatalf("old provider received incompatible process drain %s: %v", raw, err)
	}
	if len(loop.sem) != 1 || len(loop.snapshotHandles()) != 0 || backend.lease == nil || provider.cleanedUp != 0 {
		t.Fatalf("expected only the declared hold after retirement: occupied=%d handles=%d queued=%t cleanup=%d", len(loop.sem), len(loop.snapshotHandles()), backend.lease != nil, provider.cleanedUp)
	}
}

func TestPoolRefusalAfterWork(t *testing.T) {
	source := t.TempDir()
	initGitRepo(t, source)
	resumeCommit(t, source, "input")
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: filepath.Join(t.TempDir(), "managed"), SourceRoot: source})
	if err != nil {
		t.Fatal(err)
	}
	first := terminalLease()
	// Enable persisted stage visits so completing work marks delivery attempted.
	first.Workflow.ProcessYAML = strings.Replace(entryRefusalWorkflow, "executor_action: execute", "executor_action: execute, execution: {}", 1)
	first.ExecutionID = "executor"
	first.Contract = executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"engine": {Adapter: "fixture"}}}
	backend := &entryRefusalBackend{refuseState: "checking", drainPolicy: executor.ProcessDrainPolicy{Provider: "fixture", HoldsUnknown: true}}
	var root string
	engine := workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
		root = ws.RootDir
		drain := executor.AttemptDrainFromContext(ctx)
		if err := drain.Register(ctx, "launch"); err != nil {
			return gate.StageOutput{}, err
		}
		return gate.StageOutput{}, drain.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch", Joined: true, DrainKnown: true})
	})
	loop := newTestWorkerLoop(backend, backend, nil, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	state := &isolatedRunState{artifactRunState: artifactRunState{c: executor.RunStateContext{
		Run: first.Run, ExecutionID: first.ExecutionID, AuthorRef: "executor",
		Subject:  executor.RunStateSubject{TaskRef: first.TaskID},
		Workflow: executor.RunStateWorkflow{SHA256: "sha"},
	}}}
	loop.SetRunCapabilityFactory(func(context.Context, executor.TaskLease) (RunExecutionCapabilities, error) {
		return RunExecutionCapabilities{ExecutionSettingsVersion: 1, RunStates: state}, nil
	})
	runErr := runRefusedAcquisition(t, loop, first, backend)
	if len(state.s.StageVisits) != 1 || state.s.StageVisits[0].Status != "complete" {
		t.Fatalf("expected completed visit, got %+v: %v", state.s.StageVisits, runErr)
	}
	var recovery *executor.GateEvaluationRecoveryError
	if errors.As(runErr, &recovery) || root == "" || backend.drains[0].State != "proven_drained" || len(loop.sem) != 0 {
		t.Fatalf("post-work refusal: trace=%v drains=%+v occupied=%d err=%v", backend.trace.snapshot(), backend.drains, len(loop.sem), runErr)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(root), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(raw, &record); err != nil || record.RecoveryDisposition != executor.WorktreeInspectionOnly {
		t.Fatalf("disposition=%q decode=%v run=%v", record.RecoveryDisposition, err, runErr)
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal(err)
	}
}
