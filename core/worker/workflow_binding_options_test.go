package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

const bindingSequence = terminalProcess + ` - {transition: {from: working, to: checked}, gate: middle, value: 17}
 - {transition: {from: working, to: checked}, gate: last}
`

func runBindingFixture(t *testing.T, yaml string, retry bool) (*invocationStore, *executor.TaskLease, []executor.GateInvocation) {
	t.Helper()
	store := newInvocationStore("fixture")
	lease := terminalLease()
	lease.ExecutionID = lease.TaskID + "-execution"
	lease.Workflow.ProcessYAML = yaml
	var seen []executor.GateInvocation
	runner := &wfMockGateRunner{fn: func(ctx context.Context, names []string, out gate.StageOutput) (*gate.RunResult, error) {
		inv, _ := executor.GateInvocationFromContext(ctx, names[0])
		raw, err := json.Marshal(out.Data)
		if err != nil || inv.InputHash != executor.GateInputHash(raw) {
			t.Fatalf("input=%s inv=%+v %v", raw, inv, err)
		}
		seen = append(seen, inv)
		configured := names[0] == "middle" || names[0] == "remote_check"
		if strings.Contains(string(raw), `"binding"`) != configured || configured && !strings.Contains(string(raw), `"options":{"value":17}`) {
			t.Errorf("wrong input for %s: %s", names[0], raw)
		}
		if configured && retry {
			retry = false
			return nil, context.DeadlineExceeded
		}
		return approveResult(names[0]), nil
	}}
	w := NewWorkflowRunner(&auditBackend{}, func(string) (executor.RuntimeEngine, error) {
		return &wfMockEngine{output: gate.StageOutput{Data: json.RawMessage(`{"z":9007199254740993,"a":true}`)}}, nil
	}, &wfMockProvisioner{rootDir: t.TempDir()}, runner)
	w.SetGateContextValidator(&contextObservation{})
	w.SetCheckpointStore(store)
	w.SetRetryWaitFunc(func(context.Context, time.Duration) error { return nil })
	if err := w.RunWorkflow(t.Context(), lease); err != nil {
		t.Fatal(err)
	}
	return store, lease, seen
}

func TestWorkflowBindingIsolation(t *testing.T) {
	// Reusing a gate name must neither merge its options nor select it beyond
	// the range end or before an outcome-dependent continuation.
	def, err := process.ParseAndValidate([]byte(`process: {name: repeated}
initial: a
states: [{name: a, executor_action: execute}, {name: b, executor_action: execute}, {name: c, terminal: true, terminal_kind: success}]
transitions: [{from: a, to: [b]}, {from: b, to: [c]}]
gates: {probe: {}}
gate_bindings:
 - {transition: {from: a, to: b}, gate: probe, value: 1}
 - {transition: {from: b, to: c}, gate: probe, value: 2}
`), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	limited := &WorkflowRangePlan{Range: WorkflowRange{Entry: "a", End: "b"}, States: []string{"a", "b"}}
	scope, err := workerGateScope(t.Context(), def, "a", "c", executor.ExecutionLegacy, limited)
	if err != nil || len(scope.Bindings) != 1 || scope.Bindings[0] != 0 {
		t.Fatalf("range %+v %v", scope, err)
	}
	state := def.States["a"]
	state.ArtifactHook = &process.ArtifactHook{}
	def.States["a"] = state
	scope, err = workerGateScope(t.Context(), def, "a", "c", executor.ExecutionLegacy, nil)
	if err != nil || len(scope.Bindings) != 0 {
		t.Fatalf("hook %+v %v", scope, err)
	}
	w := &WorkflowRunner{gateContextValidator: &contextObservation{}}
	hashes := func() []string {
		var out []string
		for i, b := range def.GateBindings {
			plan, err := w.observeGateEdge(t.Context(), def, terminalLease(), b.From, []int{i}, []string{b.Gate})
			if err != nil {
				t.Fatal(err)
			}
			input := WorkflowGateInput{}.forBinding(plan.bindings[0])
			if input.Binding.Index != i || input.Binding.From != b.From || input.Binding.To != b.To || string(input.Binding.Options) != string(b.Options) {
				t.Fatalf("wrong occurrence %+v", input.Binding)
			}
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, executor.GateInputHash(raw))
		}
		return out
	}
	before := hashes()
	def.GateBindings[0].Options = json.RawMessage(`{"value":3}`)
	after := hashes()
	if before[0] == after[0] || before[1] != after[1] {
		t.Fatalf("hashes %v -> %v", before, after)
	}

	_, _, seen := runBindingFixture(t, bindingSequence, false)
	if len(seen) != 3 || seen[0].InputHash != seen[2].InputHash || seen[0].InputHash == seen[1].InputHash {
		t.Fatalf("hashes %+v", seen)
	}
	auto := auditWorkflow(true) + "   value: 17\n"
	_, _, seen = runBindingFixture(t, auto, false)
	if len(seen) != 1 || seen[0].State != "inspect" {
		t.Fatalf("auto %+v", seen)
	}
	def, err = process.ParseAndValidate([]byte(strings.Replace(auto+"gates: {remote_check: {},first: {}}\n", "gate_bindings:\n", "gate_bindings:\n - {transition: {from: inspect, to: done}, gate: first, auto: true}\n", 1)), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	full := &contextObservation{}
	if err := ValidateWorkerGateContext(t.Context(), def, "inspect", "done", executor.ExecutionLegacy, nil, full); err != nil || len(full.scope.Bindings) != 2 {
		t.Fatalf("full %+v %v", full, err)
	}
	_, _, seen = runBindingFixture(t, strings.Replace(auto, "gate_bindings:\n", "gate_bindings:\n - {transition: {from: inspect, to: done}, gate: first, auto: true}\n", 1), false)
	if len(seen) != 2 || seen[1].GateName != "remote_check" {
		t.Fatalf("auto %+v", seen)
	}
	obs := &contextObservation{}
	plan := &WorkflowRangePlan{Range: WorkflowRange{Entry: "inspect", End: "done"}, States: []string{"inspect", "done"}}
	if err := ValidateWorkerGateContext(t.Context(), def, "inspect", "done", executor.ExecutionLegacy, plan, obs); err != nil || len(obs.scope.Bindings) != 2 {
		t.Fatalf("range %+v %v", obs, err)
	}
}

func TestBindingRetryIdentity(t *testing.T) {
	_, _, seen := runBindingFixture(t, bindingSequence, true)
	if len(seen) != 4 || seen[1].InvocationID == "" || seen[1].InvocationID != seen[2].InvocationID || seen[1].InputHash != seen[2].InputHash {
		t.Fatalf("retry %+v", seen)
	}
}

func TestResumeBindingSequence(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	store, lease, original := runBindingFixture(t, bindingSequence, false)
	recovered := map[int]bool{}
	for _, cp := range store.saved() {
		n := len(cp.PassedGates)
		if n >= 3 || recovered[n] || len(cp.Invocations) == 0 {
			continue
		}
		if !strings.Contains(string(cp.StageOutput), `"version":2`) {
			t.Fatalf("missing sequence %s", cp.StageOutput)
		}
		recovered[n] = true
		restart := newInvocationStore("fixture")
		cp.WorkspacePath = t.TempDir()
		restart.add(cp)
		probe := &dispatchProbe{store: restart}
		reporter := &rrRecordingBackend{resumeMockBackend: &resumeMockBackend{}}
		gates := &wfMockGateRunner{fn: func(ctx context.Context, names []string, out gate.StageOutput) (*gate.RunResult, error) {
			input := out.Data.(WorkflowGateInput)
			if input.Root != cp.WorkspacePath || (input.Binding != nil) != (names[0] == "middle") {
				t.Fatalf("wrong rebased input %+v", input)
			}
			if raw, ok := input.Artifact.(json.RawMessage); !ok || string(raw) != `{"z":9007199254740993,"a":true}` {
				t.Fatalf("lost artifact: %s", raw)
			}
			return probe.RunGates(ctx, names, out)
		}}
		loop := newWorkerLoopForResume(reporter, gates, restart)
		loop.leaser.(*fixtureRenewalLeaser).savedRun = lease.Run
		if err := loop.processCheckpoint(t.Context(), &cp); err != nil {
			t.Fatalf("resume after %d: %v", n, err)
		}
		for _, row := range reporter.records {
			if row.FromState != "working" || row.ToState != "checked" {
				t.Fatalf("lost edge %+v", row)
			}
		}
		if len(probe.seen) != 3-n || len(reporter.records) != 3-n {
			t.Fatalf("after %d: %+v", n, probe.seen)
		}
		for i, inv := range probe.seen {
			if inv.InvocationID != original[n+i].InvocationID {
				t.Fatalf("resumed %+v original %+v", inv, original[n+i])
			}
		}
	}
	if len(recovered) != 3 {
		t.Fatalf("crash positions %v", recovered)
	}
	cp := store.saved()[0]
	restored, err := restoreCompletionCheckpoint(&cp)
	if err != nil || !restored.verified(&cp, "fixture", lease.Run.RunID) {
		t.Fatalf("unverified original %v", err)
	}
	if restored.verified(&cp, "fixture", "foreign") {
		t.Fatal("foreign run authorized")
	}
	empty := cp
	empty.Invocations = nil
	if restored.verified(&empty, "fixture", lease.Run.RunID) {
		t.Fatal("missing identity authorized")
	}
	wrong := cp
	wrong.Invocations = append([]executor.GateInvocation{original[1]}, cp.Invocations...)
	wrong.Invocations[0].InputHash = "wrong"
	if restored.verified(&wrong, "fixture", lease.Run.RunID) {
		t.Fatal("pending sibling mismatch authorized")
	}
	blocked := cp
	blocked.Invocations = append([]executor.GateInvocation(nil), cp.Invocations...)
	blocked.Invocations[0].Status = executor.GateInvocationHumanBlocked
	restart := newInvocationStore("fixture")
	restart.add(blocked)
	probe := &dispatchProbe{store: restart}
	loop := newWorkerLoopForResume(&resumeMockBackend{}, probe, restart)
	loop.leaser.(*fixtureRenewalLeaser).savedRun = lease.Run
	var handled *executor.HandledRunError
	if err := loop.processCheckpoint(t.Context(), &blocked); !errors.As(err, &handled) || handled.Reason != executor.EscalationReasonGateInvocationBlocked || len(probe.seen) != 0 || restart.count() != 1 {
		t.Fatalf("held block: %v", err)
	}
	cp.StageOutput = []byte(strings.Replace(string(cp.StageOutput), `"value":17`, `"value":18`, 1))
	var recovery *executor.RunStateRecoveryError
	if _, err := restoreCompletionCheckpoint(&cp); !errors.As(err, &recovery) {
		t.Fatalf("corruption accepted: %v", err)
	}
}

type refusedBindingStore struct{ *invocationStore }

func (refusedBindingStore) SaveCheckpoint(context.Context, executor.GateCheckpoint) error {
	return errors.New("save refused")
}

func TestConfiguredGateRequiresDurableIdentity(t *testing.T) {
	store := newInvocationStore("fixture")
	probe := &dispatchProbe{store: store}
	w := NewWorkflowRunner(&auditBackend{}, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, probe)
	w.SetGateContextValidator(&contextObservation{})
	w.SetCheckpointStore(refusedBindingStore{store})
	lease := terminalLease()
	lease.Workflow.ProcessYAML = bindingSequence
	var persist *executor.GateInvocationPersistError
	if err := w.RunWorkflow(t.Context(), lease); !errors.As(err, &persist) || len(probe.seen) != 0 {
		t.Fatalf("failed save reached provider: %v %+v", err, probe.seen)
	}
}
