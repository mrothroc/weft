//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type wiringExtractor struct{ calls int }

func (e *wiringExtractor) Extract(spec []byte) PromptFields {
	e.calls++
	f := DefaultPromptContextExtractor().Extract(spec)
	f.Acceptance = "fixture acceptance"
	f.AcceptanceBlock = "Fixture acceptance"
	return f
}
func (*wiringExtractor) Augment(spec []byte, id, title, description string) []byte {
	return DefaultPromptContextExtractor().Augment(spec, id, title, description)
}
func (*wiringExtractor) ObservePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"adapter": {"example:inspect"}}, func(context.Context) error { return nil }, nil
}

type wiringObserver interface {
	ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error)
}
type wiringGates struct{ input WorkflowGateInput }

func (g *wiringGates) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	if input, ok := output.Data.(WorkflowGateInput); ok {
		g.input = input
	}
	return approvingGates().RunGates(context.Background(), names, output)
}
func (*wiringGates) ObserveGatePromptCapabilities(context.Context, []string) (map[string][]string, func(context.Context) error, error) {
	return map[string][]string{"inspect": {"example:inspect"}}, func(context.Context) error { return nil }, nil
}
func assertWiringObserver(t *testing.T, runner executor.GateRunnerIface, ctx context.Context) {
	t.Helper()
	observer, ok := runner.(wiringObserver)
	if !ok {
		t.Error("prompt wiring: lost gate capability observer")
		return
	}
	caps, validate, err := observer.ObserveGatePromptCapabilities(ctx, []string{"inspect"})
	if err != nil || len(caps["inspect"]) != 1 || validate == nil {
		t.Errorf("prompt wiring: invalid forwarded observer: %v %v", caps, err)
	}
}
func setWiringExtractor(t *testing.T, cfg *RunOnceConfig, e PromptContextExtractor) bool {
	t.Helper()
	field := reflect.ValueOf(cfg).Elem().FieldByName("PromptContextExtractor")
	if !field.IsValid() {
		t.Error("prompt wiring: RunOnceConfig missing PromptContextExtractor port")
		return false
	}
	value := reflect.ValueOf(e)
	if !value.Type().AssignableTo(field.Type()) {
		t.Fatalf("prompt wiring: extractor port type %v cannot carry %v", field.Type(), value.Type())
	}
	field.Set(value)
	return true
}

const wiringWorkflow = `process: {name: fixture, version: "1"}
states:
  - name: craft
    executor_action: work
    prompt_template: |
      Preserve the assigned fixture.
  - name: delivered
    terminal: true
    terminal_kind: success
initial: craft
transitions:
  - from: craft
    to: [delivered]
gate_bindings:
  - transition: {from: craft, to: delivered}
    gate: inspect
`

func TestRunOncePromptDependencyWiring(t *testing.T) {
	for _, mode := range []string{"pool", "template", "lease-workflow", "extractor-only", "flat-builder", "checkpoint-copy"} {
		t.Run(mode, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.LeaseTimeout = 5 * time.Minute
			f.lease.Workflow.ProcessYAML = wiringWorkflow
			f.lease.TaskSpec = json.RawMessage(`{"task":{"title":"Fixture title","description":"Fixture body"}}`)
			b := &poolEffectBackend{}
			e := &wiringExtractor{}
			g := &wiringGates{}
			engine := workerRuntimeEngineFunc(func(_ context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
				if mode != "flat-builder" && mode != "extractor-only" && !strings.Contains(string(lease.TaskSpec), "Preserve the assigned fixture.") {
					t.Error("prompt wiring: selected instructions did not reach engine")
				}
				return gate.StageOutput{Data: "fixture artifact"}, nil
			})
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			loop := NewWorkerLoop(b, b, b, factory, f.provider, g, WorkerIdentity{}, 1, time.Second, time.Second)
			loop.SetPromptContextExtractor(e)
			loop.runs.cadence = time.Second
			cfg := RunOnceConfig{Reporter: b, Provisioner: f.provider, EngineFactory: factory, Gates: g}
			template := NewWorkflowRunner(b, factory, f.provider, g)
			template.SetPromptContextExtractor(e)
			if mode == "pool" || mode == "checkpoint-copy" {
				cfg = loop.runOnceExecutor().config
				field := reflect.ValueOf(cfg).FieldByName("PromptContextExtractor")
				if !field.IsValid() {
					t.Error("prompt wiring: pool config omitted PromptContextExtractor")
				} else if field.Interface() != e {
					t.Error("prompt wiring: pool config lost original extractor")
				}
			}
			if mode == "template" {
				cfg.Workflow = template
			}
			if mode == "lease-workflow" || mode == "extractor-only" || mode == "flat-builder" {
				if !setWiringExtractor(t, &cfg, e) {
					return
				}
			}
			if mode == "flat-builder" {
				// The builder exists independently; the explicit port must
				// replace its default extractor without changing flat mode.
				template.SetPromptContextExtractor(nil)
				cfg.Workflow = template
			}
			if mode == "extractor-only" || mode == "flat-builder" {
				f.lease.Workflow = nil
				f.lease.Contract.GateNames = []string{"inspect"}
			}
			lease, h, err := loop.captureExecution(t.Context(), f.lease, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer loop.retireExecution(h)
			if err := loop.startLeaseRenewal(h, f.lease.LeaseTimeout, false); err != nil {
				t.Fatal(err)
			}
			if mode == "checkpoint-copy" {
				copy := loop.executionLoop(h)
				if copy.workflowRunner == nil || copy.workflowRunner.promptCtxExtractor != e {
					t.Error("prompt wiring: checkpoint copy lost extractor")
				}
				assertWiringObserver(t, copy.gateRunner, h.Context())
				return
			}
			r := NewRunOnceExecutor(cfg)
			d, err := r.guardRunEffects(h.Context(), h, lease, 1, "workspace_result")
			if err != nil {
				t.Fatal(err)
			}
			defer d.closeWorkspace()
			if mode == "extractor-only" {
				if d.workflow != nil {
					t.Error("prompt wiring: extractor-only flat config fabricated a workflow runner")
				}
			} else if d.workflow == nil || d.workflow.promptCtxExtractor != e {
				t.Error("prompt wiring: seam builder lost original extractor")
			}
			assertWiringObserver(t, d.gates, h.Context())
			if mode == "flat-builder" {
				assertWiringObserver(t, newRuntimeGateRunner(lease, d.gates, d.workspace, d.workflow), h.Context())
			}
			// Use the actual public invocation as well as observing the scoped deps.
			observation, err := r.RunOnce(h.Context(), RunInput{Lease: *lease, Authority: b, RenewalCadence: time.Second, NextSequence: 1, handle: h})
			if mode == "extractor-only" {
				var recovery *executor.WorkspaceResultRecoveryError
				if !errors.As(err, &recovery) || !strings.Contains(err.Error(), "managed gate input requires workflow runner") {
					t.Fatalf("prompt wiring: extractor-only flat run lost builder refusal: %v", err)
				}
				if e.calls != 0 {
					t.Errorf("prompt wiring: extractor used without builder: calls=%d", e.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("fixture run failed before observing wiring: %v", err)
			}
			if e.calls == 0 {
				t.Error("prompt wiring: configured extractor was never used")
			}
			if mode == "flat-builder" {
				if observation.Mode != "no-workflow" {
					t.Errorf("prompt wiring: flat builder changed execution mode: %q", observation.Mode)
				}
				if g.input.Title != "Fixture title" || g.input.Acceptance != "fixture acceptance" || !g.input.WorkspaceManaged || g.input.Artifact != "fixture artifact" {
					t.Errorf("prompt wiring: flat input lost builder facts: %+v", g.input)
				}
			}
		})
	}
}
func TestRunOncePromptObserverAbsence(t *testing.T) {
	f := newTrustWorkspace(t, false)
	b := &poolEffectBackend{}
	loop := NewWorkerLoop(b, b, b, nil, f.provider, approvingGates(), WorkerIdentity{}, 1, time.Second, time.Second)
	loop.runs.cadence = time.Second
	lease, h, err := loop.captureExecution(t.Context(), f.lease, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer loop.retireExecution(h)
	if err := loop.startLeaseRenewal(h, 5*time.Minute, false); err != nil {
		t.Fatal(err)
	}
	r := loop.runOnceExecutor()
	d, err := r.guardRunEffects(h.Context(), h, lease, 1, "workspace_result")
	if err != nil {
		t.Fatal(err)
	}
	defer d.closeWorkspace()
	if _, ok := d.gates.(wiringObserver); ok {
		t.Fatal("prompt wiring: wrapper invented absent gate observer")
	}
}

// An extractor supplies prompt fields, not permission to synthesize the managed
// flat gate-input builder. Exercise the public seam and its recovery contract.
func TestRunOnceExtractorOnlyManagedFlatRequiresBuilder(t *testing.T) {
	f := newTrustWorkspace(t, false)
	f.lease.LeaseTimeout = 5 * time.Minute
	f.lease.Workflow = nil
	f.lease.Contract.GateNames = []string{"inspect"}
	b := &poolEffectBackend{}
	e := &wiringExtractor{}
	g := &wiringGates{}
	engine := workerRuntimeEngineFunc(func(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
		return gate.StageOutput{Data: "fixture artifact"}, nil
	})
	r := NewRunOnceExecutor(RunOnceConfig{
		Reporter: b, Provisioner: f.provider, Gates: g,
		PromptContextExtractor: e,
		EngineFactory:          func(string) (executor.RuntimeEngine, error) { return engine, nil },
	})
	_, err := r.RunOnce(t.Context(), RunInput{
		Lease: *f.lease, Authority: b, RenewalCadence: time.Second, NextSequence: 1,
	})
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || !strings.Contains(err.Error(), "managed gate input requires workflow runner") {
		t.Fatalf("extractor-only managed flat run must remain refused with managed gate input requires workflow runner; got %v", err)
	}
	if e.calls != 0 {
		t.Fatalf("extractor-only managed flat run fabricated a prompt builder: extractor calls=%d", e.calls)
	}
	if g.input.Root != "" {
		t.Fatalf("refused run reached the gate validator: %+v", g.input)
	}
}
