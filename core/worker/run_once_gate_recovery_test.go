//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type mergeManagedProvider struct {
	executor.LeaseWorkspaceProvisioner
	cleanups *atomic.Int32
}

func (p mergeManagedProvider) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return mergeManagedProvider{scoped, p.cleanups}, nil
}
func (p mergeManagedProvider) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.cleanups.Add(1)
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

// Retain a real managed allocation while deliberately hiding its scoping capability.
type mergeMissingWorkspaceWrapper struct {
	workspace *executor.Workspace
	provider  executor.Provisioner
	cleanups  *atomic.Int32
}

func (p mergeMissingWorkspaceWrapper) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return p.workspace, nil
}
func (p mergeMissingWorkspaceWrapper) Cleanup(ctx context.Context, ws *executor.Workspace) error {
	p.cleanups.Add(1)
	return p.provider.Cleanup(ctx, ws)
}

func TestRunOnceManagedGateCaptureRecovery(t *testing.T) {
	for _, fault := range []string{"allocation_identity", "missing_managed_wrapper", "valid_snapshot"} {
		t.Run(fault, func(t *testing.T) { testRunOnceManagedGateCapture(t, fault) })
	}
}
func TestRunOnceManagedFlatNilBuilderRefuses(t *testing.T) {
	testRunOnceManagedGateCapture(t, "nil_builder")
}

func testRunOnceManagedGateCapture(t *testing.T, fault string) {
	t.Helper()
	f := newTrustWorkspace(t, false)
	f.lease.Workflow = nil
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Contract.GateNames = []string{"inspect"}
	f.lease.Contract.RevisionBudget = 1
	backend := &poolEffectBackend{}
	store := newCPMockCheckpointStore()
	var cleanups atomic.Int32
	base := mergeManagedProvider{f.provider, &cleanups}
	var provider executor.Provisioner = base
	var faultGuard *managedIdentityFault
	var workspace *executor.Workspace
	var identity *executor.ManagedWorkspaceIdentity
	if fault == "allocation_identity" {
		faultGuard = newManagedIdentityFault(base)
		provider = faultGuard
	}
	if fault == "missing_managed_wrapper" {
		var err error
		workspace, err = f.provider.Provision(t.Context(), executor.ProvisionOptsFromLease(*f.lease))
		if err != nil {
			t.Fatal(err)
		}
		provider = mergeMissingWorkspaceWrapper{workspace, f.provider, &cleanups}
	}
	checkpoint := executor.GateCheckpoint{TaskID: f.lease.TaskID, LeaseToken: f.lease.LeaseToken, LeaseGeneration: f.lease.LeaseGeneration, StageOutput: []byte(`"retained evidence"`)}
	engine := &trustEngine{run: func(ws *executor.Workspace) {
		workspace, identity = ws, ws.ManagedIdentity
		checkpoint.WorkspacePath = ws.RootDir
		store.checkpoints[f.lease.TaskID] = &checkpoint
		if faultGuard != nil {
			faultGuard.HideIdentity(ws)
		}
	}}
	t.Cleanup(func() {
		if workspace != nil {
			if faultGuard != nil {
				faultGuard.RestoreIdentity(workspace, identity)
			} else {
				workspace.ManagedIdentity = identity
			}
			if _, err := os.Stat(workspace.RootDir); err == nil {
				if err := f.provider.Cleanup(context.Background(), workspace); err != nil {
					t.Errorf("fixture cleanup: %v", err)
				}
			}
		}
	})
	evaluations := 0
	gates := &wfMockGateRunner{fn: func(_ context.Context, _ []string, output gate.StageOutput) (*gate.RunResult, error) {
		evaluations++
		input, ok := output.Data.(WorkflowGateInput)
		if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil || input.Root != workspace.RootDir {
			t.Errorf("valid managed snapshot not forwarded: %#v", output.Data)
		}
		return &gate.RunResult{Accepted: true, Results: []gate.GateResult{{GateName: "inspect", Passed: true}}}, nil
	}}
	builder := NewWorkflowRunner(backend, nil, f.provider, gates)
	if fault == "nil_builder" {
		builder = nil
	}
	var sink *runOnceSinkSpy
	run := NewRunOnceExecutor(RunOnceConfig{Workflow: builder, Reporter: backend, Provisioner: provider, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, Gates: gates, Checkpoints: store, WrapSink: func(base executor.EventSink) executor.EventSink { sink = &runOnceSinkSpy{base: base}; return sink }})
	expectation := "workspace_result"
	if fault == "missing_managed_wrapper" {
		expectation = "observational"
	}
	observation, err := run.RunOnce(t.Context(), RunInput{ResultExpectation: expectation, Lease: *f.lease, Authority: backend, NextSequence: 1, RenewalCadence: 30 * time.Second})
	if fault == "valid_snapshot" {
		if err != nil || evaluations != 1 || len(backend.results) != 1 || backend.results[0].WorkspaceResultRef == nil || !observation.Terminal.Confirmed {
			t.Fatalf("valid flat managed snapshot/result failed: err=%v evaluations=%d observation=%+v", err, evaluations, observation)
		}
		return
	}
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) {
		t.Fatalf("capture did not return typed unreported recovery: %v", err)
	}
	if evaluations != 0 || engine.calls != 1 || len(backend.records) != 0 || len(backend.results) != 0 || observation.Terminal.Attempted {
		t.Fatalf("recovery evaluated, retried or reported: evaluations=%d engines=%d audits=%d results=%d terminal=%+v", evaluations, engine.calls, len(backend.records), len(backend.results), observation.Terminal)
	}
	trace := strings.Join(backend.trace.snapshot(), ",")
	if strings.Contains(trace, "fail") || strings.Contains(trace, "escalate") || strings.Contains(trace, "audit:") {
		t.Fatalf("capture entered provider-error or terminal policy: %s", trace)
	}
	if store.saveCount != 0 || store.deleteCount != 0 || !reflect.DeepEqual(store.get(f.lease.TaskID), &checkpoint) || cleanups.Load() != 0 {
		t.Fatalf("capture changed retained material: saves=%d clears=%d cleanups=%d", store.saveCount, store.deleteCount, cleanups.Load())
	}
	for _, event := range sink.snapshot() {
		if event.Kind == "gate_evaluation" || event.Kind == "terminal_outcome" || event.Kind == "checkpoint_save" || event.Kind == "checkpoint_clear" {
			t.Errorf("recovery emitted forbidden effect %s", event.Kind)
		}
	}
	if workspace == nil {
		t.Fatal("managed workspace was not provisioned")
	}
	if _, err := os.Stat(workspace.RootDir); err != nil {
		t.Fatalf("recovery discarded managed material: %v", err)
	}
	if identity == nil || trustGit(t, f.repo, "rev-parse", "--verify", identity.Branch) == "" {
		t.Fatal("recovery lost retained named branch")
	}
}
