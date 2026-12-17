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
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

type artifactRunState struct {
	executor.RunStateStore
	c       executor.RunStateContext
	s       executor.RunState
	started bool
}

func (s *artifactRunState) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return s.c, nil
}
func (s *artifactRunState) Load(context.Context, string) (executor.RunState, error) {
	if !s.started {
		return s.s, executor.ErrRunStateNotFound
	}
	return s.s, nil
}
func (s *artifactRunState) Apply(_ context.Context, _ uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.started = true
	s.s.Revision++
	switch m.Kind {
	case "begin_visit":
		s.s.StageVisits = append(s.s.StageVisits, executor.RunStateVisit{Number: uint64(len(s.s.StageVisits) + 1), Stage: m.Stage, ActorRef: m.ActorRef, Status: "in_flight"})
	case "complete_visit":
		v := &s.s.StageVisits[len(s.s.StageVisits)-1]
		v.Status = "complete"
		v.Output = m.Output
	}
	return executor.RunStateReceipt{Revision: s.s.Revision}, nil
}

type artifactRunEngine struct {
	write    bool
	calls    int
	returned *bool
}

func (e *artifactRunEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (out gate.StageOutput, err error) {
	e.calls++
	if !json.Valid(lease.TaskSpec) {
		return gate.StageOutput{}, errors.New("artifact instructions broke the task payload JSON")
	}
	defer func() {
		if e.write {
			err = os.WriteFile(filepath.Join(ws.RootDir, ".weft/artifacts/output.md"), []byte("joined engine output"), 0600)
		}
		*e.returned = true
	}()
	return gate.StageOutput{Data: "original"}, nil
}

type afterExitHooks struct {
	artifactHookFixture
	returned *bool
	t        *testing.T
}

func (h *afterExitHooks) Invoke(ctx context.Context, r executor.ArtifactRequest) (executor.ArtifactAck, error) {
	if r.Phase == "publish" && !*h.returned {
		h.t.Fatal("published before Execute returned")
	}
	return h.artifactHookFixture.Invoke(ctx, r)
}
func TestArtifactWorkflowAfterExitAndClosedFailures(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`
	type artifactCase struct {
		name, reason                   string
		write, missing, fail, mismatch bool
	}
	// Both placements run declared output stages through the same hook path.
	for _, placement := range []string{"adhoc", "pool"} {
		for _, tc := range []artifactCase{{name: "success", write: true}, {name: "missing-artifact", reason: "ARTIFACT_MISSING"}, {name: "missing-hook", missing: true, reason: "ARTIFACT_HOOK_UNAVAILABLE"}, {name: "hook-failed", fail: true, write: true, reason: "ARTIFACT_HOOK_FAILED"}, {name: "ack-mismatch", mismatch: true, write: true, reason: "ARTIFACT_ACK_MISMATCH"}} {
			t.Run(placement+"/"+tc.name, func(t *testing.T) {
				root := t.TempDir()
				returned := false
				engine := &artifactRunEngine{write: tc.write, returned: &returned}
				hooks := &afterExitHooks{artifactHookFixture: artifactHookFixture{fail: tc.fail, mismatch: tc.mismatch}, returned: &returned, t: t}
				run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
				lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: json.RawMessage(`{"task":{"title":"opaque payload","description":"preserve me"},"custom":"retained"}`), ExecutionID: "executor", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture", Workflow: &executor.WorkflowSpec{ProcessYAML: raw}, Contract: executor.TaskContract{ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}}
				state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "executor", AuthorRef: "executor", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
				backend := &wfMockBackend{}
				w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: root}, nil)
				w.executionSettingsVersion = 1
				w.runStates = state
				if !tc.missing {
					w.artifactHooks = hooks
				}
				err := w.RunWorkflow(context.Background(), lease)
				if tc.reason != "" {
					if err == nil || !strings.Contains(err.Error(), tc.reason) {
						t.Fatalf("want %s got %v", tc.reason, err)
					}
					if len(backend.completeCalls) != 0 {
						t.Fatal("advanced after failed artifacts")
					}
					if tc.missing && engine.calls != 0 {
						t.Fatal("engine ran without hook")
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					if len(backend.completeCalls) != 1 || hooks.published != 1 {
						t.Fatal("no completion")
					}
					if len(state.s.StageVisits) != 1 || !strings.Contains(state.s.StageVisits[0].Output.Content, "artifact_receipt") {
						t.Fatal("ack not persisted")
					}
				}
				if tc.mismatch {
					var recovery *executor.ArtifactRecoveryError
					if !errors.As(err, &recovery) {
						t.Fatal("ack mismatch did not require recovery")
					}
				}
			})
		}
	}
}

// This bypasses admission deliberately: an already admitted run can loop back
// into an output stage. A run admitted without a settings contract (legacy mode)
// cannot execute it, and an unknown placement has no staged runner at all. The
// entry guard must win even with no finalizer, hook or workspace configured,
// before resolving an engine or preparing files.
func TestArtifactPoolStageEntryBeforeEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	def := &process.ProcessDefinition{States: map[string]process.State{"compose": {Outputs: []process.OutputArtifact{{Name: "result", Path: ".weft/artifacts/result.md"}}}}}
	for _, tc := range []struct{ placement, reason string }{{"pool", executor.ExecutionContractUnsupported}, {"", "ARTIFACT_PLACEMENT_UNSUPPORTED"}} {
		calls := 0
		w := &WorkflowRunner{engineFactory: func(string) (executor.RuntimeEngine, error) { calls++; return nil, errors.New("engine effect") }}
		_, err := w.executeWorkAttempt(context.Background(), nil, &executor.TaskLease{Run: executor.RunBinding{Placement: tc.placement}}, nil, def, "compose", "", 0)
		var refusal *executor.ExecutionPlacementError
		if !errors.As(err, &refusal) || refusal.Reason != tc.reason || refusal.State != "compose" || calls != 0 {
			t.Fatalf("placement %q stage-entry refusal=%v engine effects=%d", tc.placement, err, calls)
		}
	}
}

func TestArtifactPoolLoopBackBeforeEngine(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := `process: {name: opaque}
initial: compose
states:
 - name: compose
   executor_action: compose
   outputs: [{name: result, path: .weft/artifacts/result.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: implement, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [implement, done]}
 - {from: implement, to: [compose]}
`
	returned := false
	engine := &artifactRunEngine{returned: &returned}
	factoryCalls := 0
	backend := &wfMockBackend{}
	w := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { factoryCalls++; return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, nil)
	lease := &executor.TaskLease{Run: executor.RunBinding{Placement: "pool"}, TaskID: "task", LeaseToken: "token", TaskSpec: json.RawMessage(`{"task":{}}`), Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "implement"}}
	// No settings contract: the run is admitted legacy and its loop-back into
	// the output stage is refused at entry.
	err := w.RunWorkflow(context.Background(), lease)
	var refusal *executor.ExecutionPlacementError
	if !errors.As(err, &refusal) || refusal.Reason != executor.ExecutionContractUnsupported || refusal.State != "compose" {
		t.Fatalf("loop-back refusal: %v", err)
	}
	if engine.calls != 1 || factoryCalls != 1 {
		t.Fatalf("want only the admitted work engine: executions=%d factories=%d", engine.calls, factoryCalls)
	}
	if len(backend.completeCalls) != 0 {
		t.Fatal("completed after refused loop-back")
	}
}

func TestApprovalSupersededInput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*executor.ArtifactStageOutput, *process.State, *string)
	}{
		{name: "direct"},
		{name: "look-ahead", change: func(_ *executor.ArtifactStageOutput, _ *process.State, from *string) { *from = "bridge" }},
		{name: "no-declaration", change: func(_ *executor.ArtifactStageOutput, s *process.State, _ *string) { s.ArtifactHook = nil }},
		{name: "no-output", change: func(_ *executor.ArtifactStageOutput, s *process.State, _ *string) { s.Outputs = nil }},
		{name: "ordinary-stage", change: func(_ *executor.ArtifactStageOutput, s *process.State, _ *string) { s.Execution = nil }},
		{name: "inherited", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Hook = process.ArtifactHook{} }},
		{name: "read", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Receipt.Phase = "read" }},
		{name: "earlier-stage", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Receipt.Binding.Stage = "source" }},
		{name: "no-visit", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Receipt.Binding.Visit = 0 }},
		{name: "pending", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Receipt.Review = "pending" }},
		{name: "unacknowledged", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) {
			d.Receipt.LifecycleAcknowledged = false
		}},
		{name: "unsatisfied", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) {
			d.Receipt.LifecycleSatisfied = false
		}},
		{name: "no-receipt", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Receipt.Receipt = "" }},
		{name: "no-input", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Inputs = nil }},
		{name: "multiple-inputs", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) {
			d.Inputs = append(d.Inputs, d.Inputs[0])
		}},
		{name: "wrong-anchor", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) {
			d.Inputs[0].Binding.Stage = "other"
		}},
		{name: "different-reference", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Inputs[0].StoredRef = "other" }},
		{name: "same-revision", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) {
			d.Inputs[0].Revision = d.Receipt.Revision
		}},
		{name: "empty-revision", change: func(d *executor.ArtifactStageOutput, _ *process.State, _ *string) { d.Inputs[0].Revision = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := process.ArtifactHook{Handler: "opaque"}
			state := process.State{
				ArtifactHook: &hook, Outputs: []process.OutputArtifact{{Name: "result"}},
				Execution: &process.ExecutionSettings{IndependentOf: "source"},
			}
			data := executor.ArtifactStageOutput{
				Hook: hook,
				Inputs: []executor.ArtifactInput{{
					Binding: executor.ArtifactBinding{Stage: "source"}, StoredRef: "ref", Revision: "prior",
				}},
				Receipt: executor.ArtifactAck{
					Binding: executor.ArtifactBinding{Stage: "inspect", Visit: 2},
					Phase:   "publish", Review: "approved", Receipt: "receipt", StoredRef: "ref", Revision: "current",
					LifecycleAcknowledged: true, LifecycleSatisfied: true,
				},
			}
			from := "inspect"
			if tc.change != nil {
				tc.change(&data, &state, &from)
			}
			if got, want := approvalSupersededInput(state, "inspect", from, gate.StageOutput{Data: data}), tc.change == nil; got != want {
				t.Errorf("approval superseded input = %v, want %v", got, want)
			}
		})
	}
}

func TestSupersededApprovalGateVerdict(t *testing.T) {
	refused := errors.New("fixture delivery refused")
	for _, placement := range []string{"adhoc", "pool"} {
		for _, tc := range []struct {
			name, policy                             string
			writes                                   []string
			superseded                               bool
			pass, dispute, auditRefused, failRefused bool
		}{
			{name: "rejected", superseded: true, policy: "fail", writes: []string{"record", "fail"}},
			{name: "passed", superseded: true, pass: true, policy: "none", writes: []string{"record"}},
			{name: "ordinary", policy: "none", writes: []string{"record"}},
			{name: "disputed", superseded: true, dispute: true, policy: "escalate", writes: []string{"record"}},
			{name: "audit-refused", superseded: true, auditRefused: true, writes: []string{"record"}},
			{name: "terminal-refused", superseded: true, failRefused: true, policy: "fail", writes: []string{"record", "fail"}},
		} {
			t.Run(placement+"/"+tc.name, func(t *testing.T) {
				backend := &auditRecoveryBackend{}
				if tc.auditRefused {
					backend.writeErr = refused
				}
				if tc.failRefused {
					backend.failErr = refused
				}
				lease := &executor.TaskLease{TaskID: "fixture", LeaseToken: "token", LeaseGeneration: "generation", Run: executor.RunBinding{Placement: placement}}
				runner := &WorkflowRunner{reporter: backend}
				runner.finalizer = runner.newFinalizer(t.Context(), lease)
				if tc.dispute {
					runner.dispute.source = executor.GateEvaluationRecord{FromState: "inspect", ToState: "next", GateName: "check"}
					runner.dispute.request.Disputes = []executor.GateDispute{{}}
				}
				result := &gate.RunResult{Accepted: true}
				result.Merge(gate.GateResult{GateName: "check", Passed: tc.pass})
				err := runner.applyWorkflowGateVerdict(t.Context(), lease, "inspect", "next", "check", 0, result, nil, tc.superseded)
				if !slices.Equal(backend.order, tc.writes) {
					t.Fatalf("effects = %v, want %v: %v", backend.order, tc.writes, err)
				}
				if tc.policy != "" && (len(backend.records) != 1 || backend.records[0].PolicyAction != tc.policy) {
					t.Fatalf("expected one audit with policy %s, got %+v", tc.policy, backend.records)
				}
				switch {
				case tc.auditRefused:
					var recovery *executor.GateEvaluationRecoveryError
					if !errors.As(err, &recovery) || !errors.Is(err, refused) {
						t.Fatalf("expected audit recovery, got %v", err)
					}
				case tc.failRefused:
					var terminal *executor.TerminalReportError
					if !errors.As(err, &terminal) || !errors.Is(err, refused) {
						t.Fatalf("expected terminal delivery refusal, got %v", err)
					}
				case tc.policy == "fail":
					var handled *executor.HandledRunError
					if !errors.As(err, &handled) || !strings.HasPrefix(handled.Reason, "GATE_REJECTED:") {
						t.Fatalf("expected handled rejection, got %v", err)
					}
				case err != nil:
					t.Fatalf("expected ordinary disposition, got %v", err)
				}
			})
		}
	}
}

type pinnedApprovalFixture struct {
	artifactHookFixture
	input    executor.ArtifactInput
	refusals []error
}

func (f *pinnedApprovalFixture) PlanArtifactStage(context.Context, process.State, executor.ArtifactBinding, executor.RunState) (executor.ArtifactStagePlan, error) {
	return executor.ArtifactStagePlan{Mode: "execute", Inputs: []executor.ArtifactInput{f.input}}, nil
}

func (f *pinnedApprovalFixture) Invoke(ctx context.Context, request executor.ArtifactRequest) (executor.ArtifactAck, error) {
	ack, err := f.artifactHookFixture.Invoke(ctx, request)
	if request.Phase == "publish" && err == nil {
		if len(f.refusals) > 0 {
			refusal := f.refusals[0]
			f.refusals = f.refusals[1:]
			return executor.ArtifactAck{}, refusal
		}
		ack.Review = "approved"
	}
	return ack, err
}

type artifactRunIdentity struct{}

func (artifactRunIdentity) ResolveStageIdentity(context.Context, executor.RunStateContext, string, executor.AffinitySession) (StageIdentity, error) {
	return StageIdentity{Principal: "fixture-inspector", PortabilityScope: "fixture-inspector-scope"}, nil
}

type refuseVisitWrite struct{ *artifactRunState }

func (s refuseVisitWrite) Apply(ctx context.Context, rev uint64, m executor.RunStateMutation) (executor.RunStateReceipt, error) {
	if m.Kind == "complete_visit" {
		return executor.RunStateReceipt{}, &executor.RunStateRecoveryError{Err: errors.New("visit write failed")}
	}
	return s.artifactRunState.Apply(ctx, rev, m)
}

func TestApprovalWithoutSupersessionAllowsRetry(t *testing.T) {
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	const raw = `process: {name: opaque}
initial: source
states:
 - name: source
   executor_action: compose
   execution: {session_affinity: source}
 - name: inspect
   executor_action: inspect
   execution: {independent_of: source}
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: source, to: [inspect]}
 - {from: inspect, to: [done]}
gate_bindings:
 - transition: {from: inspect, to: done}
   gate: check
`
	marked := executor.ArtifactFailure("ARTIFACT_VERDICT_INVALID", &executor.ArtifactVerdictRefusal{Message: "invalid choice", Rewrite: true})
	unmarked := executor.ArtifactFailure("ARTIFACT_VERDICT_INVALID", &executor.ArtifactVerdictRefusal{Message: "stale input"})
	for _, tc := range []struct {
		name, ref, rev string
		refusals       []error
		escalation     string
	}{
		{name: "zero-credit", refusals: []error{marked}, escalation: "BUDGET_EXHAUSTED"},
		{name: "failed-write", refusals: []error{marked}},
		{name: "uncertain", refusals: []error{&executor.ArtifactRecoveryError{Err: marked}}},
		{name: "reason-only", refusals: []error{executor.ArtifactFailure("ARTIFACT_VERDICT_INVALID", nil)}},
		{name: "unmarked", refusals: []error{unmarked}},
		{name: "second-invalid", refusals: []error{marked, unmarked}, escalation: "ARTIFACT_VERDICT_REWRITE_EXHAUSTED"},
		{name: "same-revision", ref: "opaque-ref", rev: "rev-1"},
		{name: "unrelated-reference", ref: "source-ref", rev: "rev-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := executor.RunBinding{RunID: "opaque-run", Attempt: 1, DispatchedAt: time.Now().UTC(),
				Placement: "pool", Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
			lease := &executor.TaskLease{Run: run, TaskID: "task", TaskSpec: json.RawMessage(`{"task":{"title":"opaque"}}`),
				ExecutionID: "fixture", LeaseToken: "token", LeaseGeneration: "generation", RequiredEngine: "fixture",
				Workflow: &executor.WorkflowSpec{ProcessYAML: raw, StartState: "inspect"},
				Contract: executor.TaskContract{RevisionBudget: 1, ExecutionSettingsVersion: 1,
					ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "codex", Model: "fixture"}}}}
			state := &artifactRunState{
				c: executor.RunStateContext{Run: run, ExecutionID: "fixture", AuthorRef: "fixture",
					Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}},
				s: executor.RunState{AffinitySessions: map[string]executor.AffinitySession{
					"source": {Engine: "fixture", SessionID: "source-session", Principal: "fixture"},
				}},
			}
			if tc.name == "zero-credit" {
				lease.Contract.RevisionBudget = 0
			}
			if len(tc.refusals) > 0 {
				tc.ref, tc.rev = "opaque-ref", "rev-1"
			}
			hooks := &pinnedApprovalFixture{refusals: tc.refusals, input: executor.ArtifactInput{
				Binding: executor.ArtifactBinding{Stage: "source"}, StoredRef: tc.ref, Revision: tc.rev,
			}}
			backend := &wfMockBackend{}
			returned := false
			engine := &artifactRunEngine{write: true, returned: &returned}
			gates := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				result := &gate.RunResult{Accepted: true}
				result.Merge(gate.GateResult{GateName: "check", Passed: engine.calls == 2})
				return result, nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil },
				&wfMockProvisioner{rootDir: t.TempDir()}, gates)
			runner.runStates, runner.artifactHooks, runner.executionSettingsVersion = state, hooks, 1
			runner.stageIdentityResolver = artifactRunIdentity{}
			if len(tc.refusals) > 0 {
				if tc.name == "failed-write" {
					runner.runStates = refuseVisitWrite{state}
				}
				err := runner.RunWorkflow(t.Context(), lease)
				if err == nil || engine.calls != len(tc.refusals) || len(backend.auditRecords) != 0 || len(backend.completeCalls) != 0 || len(backend.failCalls) != 0 {
					t.Fatalf("unexpected execution after refusal: launches=%d, err=%v", engine.calls, err)
				}
				if tc.escalation != "" {
					if len(backend.escalateCalls) != 1 || backend.escalateCalls[0].event.Reason != tc.escalation || backend.escalateCalls[0].event.RevisionCount != len(tc.refusals)-1 {
						t.Fatalf("missing %s: %v, %v", tc.escalation, backend.escalateCalls, err)
					}
				} else if len(backend.escalateCalls) != 0 {
					t.Fatal("unexpected escalation")
				}
				return
			}
			if err := runner.RunWorkflow(t.Context(), lease); err != nil {
				t.Fatalf("ordinary retry cannot reach completion: %v", err)
			}
			if engine.calls != 2 || hooks.published != 2 || len(backend.completeCalls) != 1 ||
				len(backend.auditRecords) != 2 || backend.auditRecords[0].Outcome != "rejected" ||
				backend.auditRecords[1].Outcome != "passed" {
				t.Fatalf("expected rejection then approval: launches=%d publishes=%d completes=%d audits=%+v",
					engine.calls, hooks.published, len(backend.completeCalls), backend.auditRecords)
			}
		})
	}
}
