//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type preflightReporter struct {
	preflightBackend
	acks int
}

func (s *preflightReporter) AckTask(context.Context, string) error {
	s.acks++
	return nil
}

type preflightAuthority struct {
	ackWindowRenewer
	admissionDeclineProbe
}

func (a *preflightAuthority) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	return a.ackWindowRenewer.LeaseTask(ctx)
}

func TestRunOncePreflightFailureUsesFinalizer(t *testing.T) {
	for _, want := range []RunPreflightFailure{PreflightEvidencePolicyIncompatible, PreflightEvidenceVersionIncompatible} {
		t.Run(string(want), func(t *testing.T) {
			raw := strings.ReplaceAll(modelPreflightWorkflow, "execution: {}", "execution: {engine: stage-engine}")
			raw += "gates:\n  fixture_gate: {}\ngate_bindings:\n - transition: {from: compose, to: done}\n   gate: fixture_gate\n"
			w, lease, _, _, factories, state := preflightRunner(t, raw, "compose")
			gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				return &gate.RunResult{Accepted: true}, nil
			}}
			lease.Run.Placement = "pool"
			lease.LeaseTimeout = time.Minute
			state.c.Run = lease.Run
			lease.Contract.ExecutorDefaults["stage-engine"] = executor.ExecutorDefaults{Adapter: "fixture"}
			if want == PreflightEvidencePolicyIncompatible {
				lease.Workflow = nil
				lease.Contract.GateNames = []string{"fixture_gate"}
			}

			source := &preflightReporter{}
			authority := &preflightAuthority{}
			provisioner := w.provisioner.(*wfMockProvisioner)
			checks := 0
			config := RunOnceConfig{
				Reporter: source, Workflow: w, Provisioner: provisioner,
				EngineFactory: w.engineFactory, Gates: gates,
				RunStates: &isolatedRunState{artifactRunState: *state}, ExecutionSettingsVersion: 1,
				CompletionEvidenceVersions: map[string][]int{"fixture": {1}, "stage-engine": {2}},
				Preflight: func(ctx context.Context, versions map[string][]int) RunPreflightFailure {
					checks++
					binding, bound := executor.LeaseBindingFromContext(ctx)
					if !bound || binding.Lease != lease.Run.Lease || authority.calls.Load() < 1 || ctx.Err() != nil {
						t.Error("preflight did not run under a renewed, live acquisition")
					}
					if executor.RunEventSessionFromContext(ctx) != nil {
						t.Error("preflight received a reporting port")
					}
					if lease.Workflow == nil {
						if len(versions) != 1 || !slices.Equal(versions["fixture"], []int{1}) {
							t.Errorf("flat evidence versions = %v", versions)
						}
						// This job's frozen policy forbids execution evidence.
						if len(versions["fixture"]) != 0 {
							return PreflightEvidencePolicyIncompatible
						}
					} else {
						if len(versions) != 1 || !slices.Equal(versions["stage-engine"], []int{2}) {
							t.Errorf("staged evidence versions = %v", versions)
						}
						if !slices.Contains(versions["stage-engine"], executor.ExecutionEvidenceVersion) {
							return PreflightEvidenceVersionIncompatible
						}
					}
					return ""
				},
			}
			observation, err := NewRunOnceExecutor(config).RunOnce(t.Context(), RunInput{Lease: *lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			// The sink rejects terminal events without a frozen finalizer capability.
			// Count these separately from calls reaching the legacy reporter.
			reports := 0
			for _, receipt := range observation.Events {
				if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
					reports++
				}
			}
			t.Logf("finalizer reports=%d reporter fails=%d preflight calls=%d outcome=%v", reports, len(source.failCalls), checks, err)
			if reports != 1 || len(source.failCalls) != 1 || !observation.Terminal.Confirmed || observation.Terminal.Kind != executor.TerminalReportFail {
				t.Errorf("want one finalizer Fail and one reporter Fail, got terminal=%+v", observation.Terminal)
			}
			var handled *executor.HandledRunError
			if checks != 1 || !errors.As(err, &handled) || !errors.Is(err, want) {
				t.Errorf("want handled %s, got %v", want, err)
			}
			if source.acks != 0 || provisioner.provisioned != 0 || *factories != 0 || len(gates.calls) != 0 || len(source.states) != 0 ||
				len(source.completeCalls) != 0 || len(source.escalateCalls) != 0 || authority.declines.Load() != 0 {
				t.Errorf("preflight failure allowed an execution effect or decline")
			}
		})
	}
}

func TestRunOnceNonSessionPiWithoutModel(t *testing.T) {
	for _, placement := range []string{"named-provider", "pool"} {
		t.Run(placement, func(t *testing.T) {
			w, lease, source, _, _, state := preflightRunner(t, modelPreflightWorkflow, "compose")
			lease.Run.Placement = placement
			lease.LeaseTimeout = time.Minute
			lease.Contract.ExecutorDefaults["fixture"] = executor.ExecutorDefaults{Adapter: "pi"}
			config := RunOnceConfig{
				Reporter: source, Provisioner: w.provisioner, Gates: w.gateRunner,
				ExecutionSettingsVersion: 1,
			}
			if placement != "pool" {
				f := newTrustWorkspace(t, false)
				lease.Run.ProviderAdmissionKey = "accepted-key"
				lease.Contract.RepoURL = f.repo
				config.Provisioner = f.provider
				config.PlacementExecutionProfile = providerCompletionProfile(placement)
			}
			state.c.Run = lease.Run
			config.RunStates = &isolatedRunState{artifactRunState: *state}
			executions := 0
			config.EngineFactory = func(string) (executor.RuntimeEngine, error) {
				return workerRuntimeEngineFunc(func(_ context.Context, call executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
					executions++
					if call.StageExecution == nil || call.StageExecution.Adapter != "pi" || call.StageExecution.Model != "" || call.StageExecution.Session != nil {
						t.Errorf("unexpected stage settings: %+v", call.StageExecution)
					}
					return gate.StageOutput{Data: "output"}, nil
				}), nil
			}
			_, err := NewRunOnceExecutor(config).RunOnce(t.Context(), RunInput{Lease: *lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
			t.Logf("executions=%d outcome=%v", executions, err)
			if placement == "pool" {
				var model *executor.StageModelRequiredError
				if !errors.As(err, &model) || model.ReasonCode() != executor.StageModelRequired || executions != 0 || len(source.failCalls) != 1 {
					t.Fatalf("built-in pool model requirement changed: %v", err)
				}
			} else if err != nil || executions != 1 || len(source.completeCalls) != 1 {
				t.Fatalf("non-session pi did not complete: %v", err)
			}
		})
	}
}

func TestRunOnceCollectsEvidenceFromEffectiveStageEngine(t *testing.T) {
	raw := strings.ReplaceAll(modelPreflightWorkflow, "execution: {}", "execution: {engine: stage-engine}")
	w, lease, source, _, _, state := preflightRunner(t, raw, "compose")
	lease.Run.Placement, lease.LeaseTimeout = "pool", time.Minute
	state.c.Run = lease.Run
	lease.Contract.ExecutorDefaults["stage-engine"] = executor.ExecutorDefaults{Adapter: "fixture"}
	config := RunOnceConfig{
		Reporter: source, Provisioner: w.provisioner, Gates: w.gateRunner,
		RunStates: &isolatedRunState{artifactRunState: *state}, ExecutionSettingsVersion: 1,
		CompletionEvidenceVersions: map[string][]int{"stage-engine": {executor.ExecutionEvidenceVersion}},
		Preflight: func(_ context.Context, versions map[string][]int) RunPreflightFailure {
			if !slices.Contains(versions["stage-engine"], executor.ExecutionEvidenceVersion) {
				return PreflightEvidenceVersionIncompatible
			}
			return ""
		},
		EngineFactory: func(string) (executor.RuntimeEngine, error) {
			return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				count := uint32(1)
				executor.PublishExecutionObservation(ctx, executor.ExecutionObservation{SuccessfulCompletions: &count})
				return gate.StageOutput{Data: "output"}, nil
			}), nil
		},
	}
	result, err := NewRunOnceExecutor(config).RunOnce(t.Context(), RunInput{Lease: *lease, Authority: &ackWindowRenewer{}, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	if err != nil {
		t.Fatal(err)
	}
	var evidence *executor.ExecutionEvidence
	for _, receipt := range result.Events {
		if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
			var payload executor.TerminalPayload
			if err := json.Unmarshal(receipt.Event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			evidence = payload.Result.ExecutionEvidence
		}
	}
	if evidence == nil || evidence.Engine != "stage-engine" || len(evidence.Invocations) != 1 || evidence.Invocations[0].StageID != "compose" {
		t.Fatalf("expected evidence from the actual stage engine, got %+v", evidence)
	}
}

const runOnceEvidenceWorkflow = `process: {name: evidence}
initial: compose
states:
 - {name: compose, executor_action: compose, execution: {engine: stage-engine}}
 - {name: polish, executor_action: polish, execution: {}}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [polish]}
 - {from: polish, to: [done]}
gates: {fixture_gate: {}}
gate_bindings:
 - {transition: {from: polish, to: done}, gate: fixture_gate}
`

func TestRunOnceRequiredV1Evidence(t *testing.T) {
	for _, tc := range []struct {
		name, placement string
		mixed, required bool
	}{
		{name: "mixed", placement: "provider-v1", mixed: true, required: true},
		{name: "single_engine", placement: "provider-v1", required: true},
		{name: "builtin_pool", placement: "pool"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			raw := runOnceEvidenceWorkflow
			if !tc.mixed {
				raw = strings.ReplaceAll(raw, "execution: {}", "execution: {engine: stage-engine}")
			}
			_, lease, _, _, _, state := preflightRunner(t, raw, "compose")
			lease.Run = f.lease.Run
			lease.Run.Placement = tc.placement
			lease.LeaseToken, lease.LeaseGeneration = f.lease.LeaseToken, f.lease.LeaseGeneration
			lease.LeaseTimeout = 5 * time.Minute
			lease.Contract.RepoURL = f.repo
			lease.Contract.ExecutorDefaults["stage-engine"] = executor.ExecutorDefaults{Adapter: "fixture"}
			profile := executor.PlacementExecutionProfile{}
			if tc.placement != "pool" {
				lease.Run.ProviderAdmissionKey = "accepted-key"
				profile = providerCompletionProfile(tc.placement)
			}
			state.c.Run = lease.Run
			material := &poolTrustMaterial{}
			backend := &poolEffectBackend{}
			gates := approvingGates()
			var engines []string
			runner := NewRunOnceExecutor(RunOnceConfig{
				PlacementExecutionProfile:  profile,
				RequireExecutionEvidenceV1: tc.required,
				Reporter:                   backend, Gates: gates,
				Provisioner: poolTrustFault{LeaseWorkspaceProvisioner: f.provider, material: material},
				RunStates:   &isolatedRunState{artifactRunState: *state}, ExecutionSettingsVersion: 1,
				CompletionEvidenceVersions: map[string][]int{"fixture": {1}, "stage-engine": {1}},
				Preflight: func(_ context.Context, versions map[string][]int) RunPreflightFailure {
					for _, supported := range versions {
						if !slices.Contains(supported, executor.ExecutionEvidenceVersion) {
							return PreflightEvidenceVersionIncompatible
						}
					}
					return ""
				},
				EngineFactory: func(name string) (executor.RuntimeEngine, error) {
					engines = append(engines, name)
					return workerRuntimeEngineFunc(func(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
						count := uint32(1)
						executor.PublishExecutionObservation(ctx, executor.ExecutionObservation{SuccessfulCompletions: &count})
						return gate.StageOutput{Data: "output"}, nil
					}), nil
				},
			})
			observation, err := runner.RunOnce(t.Context(), RunInput{
				Lease: *lease, Authority: backend, RenewalCadence: time.Second, NextSequence: 1,
			})
			trace := backend.trace.snapshot()
			t.Logf("outcome=%v terminal=%s provisioned=%t engines=%v gates=%d trace=%v", err, observation.Terminal.Kind, material.root != "", engines, len(gates.calls), trace)
			if tc.mixed {
				want := PreflightEvidenceMixedEngines
				var handled *executor.HandledRunError
				if !errors.As(err, &handled) || !errors.Is(err, want) || backend.failReason != want.Error() {
					t.Errorf("want handled %s and sanitized report, got %v, reason=%q", want, err, backend.failReason)
				}
				terminalReports := 0
				for _, receipt := range observation.Events {
					if receipt.Event != nil && receipt.Event.Kind == "terminal_outcome" {
						terminalReports++
					}
				}
				if terminalReports != 1 || countTrace(trace, "fail") != 1 || !observation.Terminal.Confirmed ||
					observation.Terminal.Kind != executor.TerminalReportFail {
					t.Errorf("want exactly one confirmed finalizer Fail, events=%d terminal=%+v", terminalReports, observation.Terminal)
				}
				if slices.Contains(trace, "ack") || slices.Contains(trace, "state:compose") || material.root != "" ||
					len(engines) != 0 || len(gates.calls) != 0 || slices.Contains(trace, "decline") ||
					slices.Contains(trace, "escalate") || slices.Contains(trace, "complete") {
					t.Error("mixed-engine preflight allowed execution effects or another settlement")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			result, _, _ := completionEvent(t, observation)
			evidence := result.ExecutionEvidence
			if evidence == nil || evidence.Engine != "stage-engine" || len(evidence.Invocations) != 2 ||
				!slices.Equal(engines, []string{"stage-engine", "stage-engine"}) || len(gates.calls) != 1 {
				t.Fatalf("want two stage-engine observations and one gate, got evidence=%+v engines=%v gates=%d", evidence, engines, len(gates.calls))
			}
			if tc.placement == "pool" && result.WorkspaceResultRef == nil {
				t.Fatal("built-in pool lost workspace-result completion")
			}
		})
	}
}

type preflightRevokingAuthority struct {
	preflightAuthority
}

func (a *preflightRevokingAuthority) RenewLease(ctx context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
	if a.calls.Load() == 0 {
		return a.ackWindowRenewer.RenewLease(ctx, ref)
	}
	binding, _ := executor.LeaseBindingFromContext(ctx)
	return LeaseRenewal{}, &executor.LeaseLostError{Loss: executor.LeaseLoss{
		Lease: ref, ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Reason: executor.LeaseLossOwnerMismatch,
	}}
}

func TestRunOncePreflightRenewalLossSuppressesFail(t *testing.T) {
	source := &preflightReporter{}
	authority := &preflightRevokingAuthority{}
	lease := executor.TaskLease{
		Run: fixtureRun("token", "generation"), TaskID: "task", ExecutionID: "execution",
		LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", LeaseTimeout: time.Minute,
	}
	ticks := make(chan time.Time, 1)
	runner := NewRunOnceExecutor(RunOnceConfig{
		Reporter: source,
		Preflight: func(ctx context.Context, _ map[string][]int) RunPreflightFailure {
			ticks <- time.Now()
			select {
			case <-ctx.Done():
			case <-time.After(3 * time.Second):
				t.Error("renewal never canceled preflight")
			}
			return PreflightEvidencePolicyIncompatible
		},
	})
	runner.renewalTicker = func(time.Duration, execproc.TimeoutSource) (<-chan time.Time, func()) {
		return ticks, func() {}
	}
	observation, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	if !errors.Is(err, executor.ErrLeaseLost) || observation.Terminal.Attempted || len(source.failCalls) != 0 || source.acks != 0 || authority.declines.Load() != 0 {
		t.Fatalf("preflight outlived its lease: outcome=%v observation=%+v", err, observation.Terminal)
	}
}

func TestRunOncePreflightBootstrapIncompatibilityDeclines(t *testing.T) {
	source := &preflightReporter{}
	authority := &preflightAuthority{}
	lease := executor.TaskLease{
		Run: fixtureRun("token", "generation"), TaskID: "task", ExecutionID: "execution",
		LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", LeaseTimeout: time.Minute,
	}
	runner := NewRunOnceExecutor(RunOnceConfig{
		Reporter: source,
		PlacementExecutionProfile: executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
			Name: "different-placement",
		}),
		Preflight: func(context.Context, map[string][]int) RunPreflightFailure {
			t.Error("bootstrap incompatibility reached preflight")
			return PreflightEvidencePolicyIncompatible
		},
	})
	observation, err := runner.RunOnce(t.Context(), RunInput{Lease: lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1, ResultExpectation: "observational"})
	var admission *RunAdmissionError
	if !errors.As(err, &admission) || authority.declines.Load() != 1 || observation.Terminal.Attempted ||
		authority.calls.Load() != 0 || len(source.failCalls) != 0 || source.acks != 0 {
		t.Fatalf("bootstrap incompatibility did not decline: outcome=%v observation=%+v", err, observation.Terminal)
	}
}

func TestRunOnceNamedProfileAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, capability                string
		bindingKey                      string
		workerVersion, delegatedVersion int
		managed, provider               bool
	}{
		{"binding_v1", "worker_binding_v2", "", 2, 1, true, true},
		{"missing_managed_provider", "managed_workspace", "accepted-key", 2, 1, true, false},
		{"undeclared_managed_workspace", "managed_workspace", "accepted-key", 2, 1, false, true},
		{"invalid_worker_binding_declaration", "worker_binding_v2", "accepted-key", 1, 1, true, true},
		{"invalid_delegated_gates_declaration", "delegated_gates_v1", "accepted-key", 2, 0, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.Run.Placement, f.lease.Run.ProviderAdmissionKey = "provider-v1", tc.bindingKey
			f.lease.LeaseTimeout, f.lease.Workflow = time.Minute, nil
			unmanaged := &wfMockProvisioner{rootDir: f.repo}
			var provisioner executor.Provisioner = unmanaged
			material := &poolTrustMaterial{}
			if tc.provider {
				provisioner = poolTrustFault{LeaseWorkspaceProvisioner: f.provider, material: material}
			}
			source, authority := &preflightReporter{}, &preflightAuthority{}
			releases, engines, preflights := 0, 0, 0
			runner := NewRunOnceExecutor(RunOnceConfig{
				PlacementExecutionProfile: executor.NewPlacementExecutionProfile(executor.PlacementExecutionCapabilities{
					Name: f.lease.Run.Placement, ManagedWorkspace: tc.managed,
					WorkerBindingVersion: tc.workerVersion, DelegatedGatesVersion: tc.delegatedVersion,
					CompletionPolicy: executor.CompletionProviderReported,
				}),
				Reporter: source, Provisioner: provisioner, Workflow: NewWorkflowRunner(source, nil, provisioner, nil),
				Preflight: func(context.Context, map[string][]int) RunPreflightFailure {
					preflights++
					return ""
				},
				EngineFactory: func(string) (executor.RuntimeEngine, error) {
					engines++
					return &trustEngine{}, nil
				},
			})
			observation, err := runner.RunOnce(t.Context(), RunInput{
				Lease: *f.lease, Authority: authority, RenewalCadence: time.Second, NextSequence: 1,
				ResultExpectation: "observational", Release: func() { releases++ },
			})
			t.Logf("outcome=%v declines=%d renewals=%d preflights=%d engines=%d releases=%d", err, authority.declines.Load(), authority.calls.Load(), preflights, engines, releases)
			var admission *RunAdmissionError
			var placement *executor.ExecutionPlacementError
			if !errors.As(err, &admission) || !errors.As(err, &placement) ||
				placement.Reason != executor.ExecutionContractUnsupported || placement.Capability != tc.capability {
				t.Errorf("want entry refusal for %s, got %v", tc.capability, err)
			}
			if authority.declines.Load() != 1 || releases != 1 || authority.calls.Load() != 0 ||
				preflights != 0 || engines != 0 || source.acks != 0 || unmanaged.provisioned != 0 ||
				material.root != "" || observation.Terminal.Attempted || len(observation.Events) != 0 {
				t.Error("entry refusal did not decline and release once before effects")
			}
		})
	}
}
