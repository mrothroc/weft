package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"

	"wefthq.dev/weft/core/process"
)

func TestPromptObservationImmutableAndValidated(t *testing.T) {
	source := map[string][]string{"policy": {"sample:record"}}
	copied := clonePromptCapabilities(source)
	source["policy"][0] = "changed"
	if copied["policy"][0] != "sample:record" {
		t.Fatal("observation shares provider memory")
	}
	expected := errors.New("binding changed")
	called := 0
	w := &WorkflowRunner{promptObservation: &promptObservation{support: process.PromptSupport{Providers: copied}, validators: []func(context.Context) error{func(context.Context) error { called++; return expected }}}}
	if err := w.validatePromptObservation(t.Context()); !errors.Is(err, expected) || called != 1 {
		t.Fatalf("validation=%v calls=%d", err, called)
	}
	def := &process.ProcessDefinition{States: map[string]process.State{"active": {PromptTemplate: "legacy", PromptSections: &process.PromptSections{Version: 1, Sections: []process.PromptSection{{ID: "policy", Requires: []process.PromptRequirement{{Scope: "provider", Component: "policy", Name: "sample:record"}}, Text: "selected", Otherwise: "neutral"}}}}}}
	if got := w.selectedStatePrompt(def, "active"); got != "selected" {
		t.Fatal(got)
	}
	other := &WorkflowRunner{}
	if got := other.selectedStatePrompt(def, "active"); got != "neutral" {
		t.Fatal("invocation leaked support", got)
	}
}

type changingPromptExtractor struct {
	PromptContextExtractor
	failAt int
	checks int
}

func (e *changingPromptExtractor) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"policy": {"sample:record"}}, func(context.Context) error {
		e.checks++
		if e.checks >= e.failAt {
			return errors.New("selected binding changed")
		}
		return nil
	}, nil
}
func TestPromptObservationRefusesNextEngineAttempt(t *testing.T) {
	for _, failAt := range []int{1, 2, 3} {
		t.Run(fmt.Sprint(failAt), func(t *testing.T) {
			engine := &wfMockEngine{}
			backend := &wfMockBackend{}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				return rejectResult(names[0], "retry fixture"), nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{}, gates)
			e := &changingPromptExtractor{PromptContextExtractor: DefaultPromptContextExtractor(), failAt: failAt}
			runner.SetPromptContextExtractor(e)
			lease := newTestLease("fixture", "active", "done")
			lease.Workflow.ProcessYAML = observedPromptFixture
			err := runner.RunWorkflow(t.Context(), &lease)
			if err == nil || !strings.Contains(err.Error(), "selected binding changed") {
				t.Fatalf("observation error=%v", err)
			}
			want := 0
			if failAt == 3 {
				want = 1
			}
			if engine.executeCalls != want {
				t.Fatalf("binding change admitted engine: calls=%d want=%d", engine.executeCalls, want)
			}
		})
	}
}

const observedPromptFixture = `process: {name: fixture}
initial: active
states:
 - name: active
   executor_action: execute
   prompt_template: neutral
   prompt_sections:
     version: 1
     sections:
       - id: provider
         requires: [{scope: provider, component: policy, name: 'sample:record'}]
         text: supported
         otherwise: neutral
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: active, to: [done]}
gate_bindings:
 - {transition: {from: active, to: done}, gate: inspect}
`

type invocationPromptKey struct{}
type invocationPromptExtractor struct{ PromptContextExtractor }

func (invocationPromptExtractor) ObservePromptCapabilities(ctx context.Context, _ []string) (map[string][]string, func(context.Context) error, error) {
	caps := map[string][]string{}
	if ctx.Value(invocationPromptKey{}) == true {
		caps["policy"] = []string{"sample:record"}
	}
	return caps, func(context.Context) error { return nil }, nil
}
func TestPromptObservationConcurrentInvocations(t *testing.T) {
	engine := workerRuntimeEngineFunc(func(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
		enabled := ctx.Value(invocationPromptKey{}) == true
		selected := strings.Contains(string(lease.TaskSpec), "supported")
		if enabled != selected {
			return gate.StageOutput{}, fmt.Errorf("invocation exchanged prompt capabilities: enabled=%t selected=%t", enabled, selected)
		}
		return gate.StageOutput{}, nil
	})
	runner := NewWorkflowRunner(&wfMockBackend{}, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{}, approvingGates())
	runner.SetPromptContextExtractor(invocationPromptExtractor{DefaultPromptContextExtractor()})
	results := make(chan error, 2)
	for _, enabled := range []bool{false, true} {
		go func() {
			lease := newTestLease("fixture", "active", "done")
			lease.Workflow.ProcessYAML = observedPromptFixture
			results <- runner.RunWorkflow(context.WithValue(t.Context(), invocationPromptKey{}, enabled), &lease)
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if runner.promptObservation != nil {
		t.Fatal("template retained invocation observation")
	}
}
