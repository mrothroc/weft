//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestRunOnceProviderReportedComplete(t *testing.T) {
	for _, mode := range []string{"flat", "staged"} {
		t.Run(mode, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.Run.Placement = "provider-v1"
			f.lease.Run.ProviderAdmissionKey = "accepted-key"
			f.lease.LeaseTimeout = 5 * time.Minute
			var runStates executor.RunStateStore
			ack := "ack"
			if mode == "flat" {
				f.lease.Workflow = nil
			} else {
				ack = "state:working"
				f.lease.ExecutionID = "provider-execution"
				f.lease.Contract.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
				f.lease.Contract.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}
				runStates = &isolatedRunState{artifactRunState: artifactRunState{c: executor.RunStateContext{
					Run: f.lease.Run, ExecutionID: f.lease.ExecutionID, AuthorRef: "fixture",
					Subject: executor.RunStateSubject{TaskRef: f.lease.TaskID}, Workflow: executor.RunStateWorkflow{SHA256: "fixture"},
				}}}
			}
			backend := &poolEffectBackend{}
			var root string
			engine := &trustEngine{run: func(ws *executor.Workspace) {
				if ws.ManagedIdentity == nil || ws.RootDir == f.repo {
					t.Fatalf("engine did not receive a managed allocation: %+v", ws)
				}
				root = ws.RootDir
			}}
			runner := NewRunOnceExecutor(RunOnceConfig{
				PlacementExecutionProfile: providerCompletionProfile(f.lease.Run.Placement),
				ExecutionSettingsVersion:  executor.ExecutionSettingsVersion,
				Reporter:                  backend, Provisioner: f.provider, Gates: approvingGates(),
				Workflow: NewWorkflowRunner(backend, nil, f.provider, nil), RunStates: runStates,
				EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
			})
			observation, err := runner.RunOnce(t.Context(), RunInput{
				Lease: *f.lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1,
			})
			if err != nil || !observation.Terminal.Confirmed || observation.Terminal.Kind != executor.TerminalReportComplete {
				t.Fatalf("want confirmed Complete, got %v (%+v), escalation=%+v", err, observation.Terminal, backend.escalation)
			}
			result, ref, absence := completionEvent(t, observation)
			if !result.Success || result.WorkspaceResultRef != nil || ref != "null" || absence != "provider_reported" {
				t.Fatalf("expected provider-reported Complete with explicit null result reference, got success=%t typed_ref=%+v result_reference=%s reason=%q",
					result.Success, result.WorkspaceResultRef, ref, absence)
			}
			trace := backend.trace.snapshot()
			if engine.calls != 1 || len(backend.results) != 1 || backend.results[0].WorkspaceResultRef != nil ||
				!slices.Contains(trace, ack) || countTrace(trace, "complete") != 1 ||
				slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") {
				t.Fatalf("execution did not acknowledge and deliver exactly one Complete: engines=%d trace=%v results=%+v", engine.calls, trace, backend.results)
			}
			if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("managed allocation was not cleaned after confirmation: %v", err)
			}
		})
	}
}

func TestRunOnceProviderReportedRequiresManagedAdmission(t *testing.T) {
	for _, mode := range []string{"unmanaged", "unready"} {
		t.Run(mode, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.Run.Placement = "provider-v1"
			f.lease.Run.ProviderAdmissionKey = "accepted-key"
			f.lease.LeaseTimeout = 5 * time.Minute
			f.lease.Workflow = nil
			var provider executor.Provisioner
			var provisioned func() bool
			if mode == "unmanaged" {
				mock := &wfMockProvisioner{rootDir: f.repo}
				provider = mock
				provisioned = func() bool { return mock.provisioned != 0 }
			} else {
				material := &poolTrustMaterial{}
				provider = poolTrustFault{LeaseWorkspaceProvisioner: f.provider, fault: "invalid", material: material}
				provisioned = func() bool { return material.root != "" }
			}
			backend := &poolEffectBackend{}
			engine := &trustEngine{}
			runner := NewRunOnceExecutor(RunOnceConfig{
				PlacementExecutionProfile: providerCompletionProfile(f.lease.Run.Placement),
				ExecutionSettingsVersion:  executor.ExecutionSettingsVersion,
				Reporter:                  backend, Provisioner: provider, Gates: approvingGates(),
				EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
			})
			observation, err := runner.RunOnce(t.Context(), RunInput{
				Lease: *f.lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational",
			})
			var admission *RunAdmissionError
			var readiness *executor.WorkspaceProvisionError
			if mode == "unmanaged" && (!errors.As(err, &admission) || provisioned()) {
				t.Fatalf("unmanaged workspace should be refused before provisioning: %v", err)
			}
			if mode == "unready" && (!errors.As(err, &readiness) || !provisioned()) {
				t.Fatalf("managed workspace readiness did not refuse execution: %v", err)
			}
			if engine.calls != 0 || len(backend.results) != 0 || observation.Terminal.Kind == executor.TerminalReportComplete {
				t.Fatalf("workspace admission reached execution or completion: engines=%d terminal=%+v", engine.calls, observation.Terminal)
			}
		})
	}
}

type completionPolicySpoofReporter struct{ poolEffectBackend }

func (*completionPolicySpoofReporter) CompletionPolicy() executor.CompletionPolicy {
	return executor.CompletionProviderReported
}

func TestRunOnceUntrustedCompletionPolicyCannotOverrideWorkspaceResult(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc", "provider_reported"} {
		t.Run(placement, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.Run.Placement = placement
			f.lease.LeaseTimeout = 5 * time.Minute
			f.lease.Workflow = nil
			f.lease.Contract.CompletionContract = "provider_reported"
			f.lease.Run.ProviderAdmissionKey = "provider_reported"
			reporter := &completionPolicySpoofReporter{}
			profile, builtin := executor.BuiltinPlacementExecutionProfile(placement)
			if !builtin {
				profile = executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
					Name: placement, ManagedWorkspace: true, CompletionPolicy: executor.CompletionWorkspaceResult,
					WorkerBindingVersion: 2, DelegatedGatesVersion: 1,
				})
			}
			runner := NewRunOnceExecutor(RunOnceConfig{
				PlacementExecutionProfile: profile, Reporter: reporter, Provisioner: f.provider, Gates: approvingGates(),
				Workflow: NewWorkflowRunner(reporter, nil, f.provider, nil),
				EngineFactory: func(string) (executor.RuntimeEngine, error) {
					return workerRuntimeEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
						return gate.StageOutput{}, nil
					}), nil
				},
			})
			observation, err := runner.RunOnce(t.Context(), RunInput{
				Lease: *f.lease, Authority: reporter, HostAdhoc: placement == "adhoc", RenewalCadence: time.Second, NextSequence: 1,
			})
			if err != nil || !observation.Terminal.Confirmed {
				t.Fatalf("expected workspace-result completion: %v", err)
			}
			result, ref, absence := completionEvent(t, observation)
			if result.WorkspaceResultRef == nil || ref == "null" || ref == "" || absence != "" ||
				len(reporter.results) != 1 || reporter.results[0].WorkspaceResultRef == nil {
				t.Fatalf("untrusted completion policy overrode the profile: result_reference=%s reason=%q", ref, absence)
			}
		})
	}
}

func providerCompletionProfile(name string) executor.PlacementExecutionProfile {
	return executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
		Name: name, ManagedWorkspace: true, CompletionPolicy: executor.CompletionProviderReported,
		ExecutionSettingsVersion: executor.ExecutionSettingsVersion, RunStateVersion: 1,
		WorkerBindingVersion: 2, DelegatedGatesVersion: 1,
	})
}

func completionEvent(t *testing.T, observation RunObservation) (executor.RunResult, string, string) {
	t.Helper()
	var payload struct {
		executor.TerminalPayload
		ResultReference json.RawMessage `json:"result_reference"`
		AbsenceReason   string          `json:"result_absence_reason"`
	}
	count := 0
	for _, receipt := range observation.Events {
		if receipt.Event == nil || receipt.Event.Kind != "terminal_outcome" {
			continue
		}
		count++
		if !receipt.Accepted {
			t.Fatal("terminal event was not acknowledged")
		}
		if err := json.Unmarshal(receipt.Event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
	}
	if count != 1 || payload.Kind != executor.TerminalReportComplete {
		t.Fatalf("want exactly one typed Complete, got %d terminal events, kind=%v", count, payload.Kind)
	}
	return payload.Result, string(payload.ResultReference), payload.AbsenceReason
}
