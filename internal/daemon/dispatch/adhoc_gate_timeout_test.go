//go:build unix

package dispatch_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/internal/daemon/dispatch"
	pluginpkg "wefthq.dev/weft/internal/plugin"
)

const gateTimeoutWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform, prompt_template: alpha work}
 - {name: beta, executor_action: transform, prompt_template: beta work}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: verification, auto: true}
 - {transition: {from: beta, to: omega}, gate: slow_gate, auto: true}
gates: {verification: {}, slow_gate: {}}
`

type timeoutGateTransport struct{}

func (timeoutGateTransport) Send(context.Context, *pluginpkg.Request) (*pluginpkg.Response, error) {
	return &pluginpkg.Response{Result: []byte(`{"passed":true,"gate_name":"verification","violations":[]}`)}, nil
}
func (timeoutGateTransport) Listen(context.Context) <-chan pluginpkg.Message {
	ch := make(chan pluginpkg.Message)
	close(ch)
	return ch
}
func (timeoutGateTransport) Close() error { return nil }

func gateTimeoutAdapter(t *testing.T, slow time.Duration) *workergates.PluginGateRunnerAdapter {
	t.Helper()
	m := &pluginpkg.Manifest{
		Name: "fixture-timeouts",
		Bundle: &pluginpkg.Bundle{Gates: []pluginpkg.BundleGate{
			{Name: "verification", EvaluationTimeout: (10 * time.Minute).String()},
			{Name: "slow_gate", EvaluationTimeout: slow.String()},
		}},
	}
	pm := pluginpkg.NewPluginManager()
	pm.InsertTestPlugin("fixture-timeouts", &pluginpkg.ManagedPlugin{
		Discovered:  pluginpkg.DiscoveredPlugin{Manifest: m, Source: pluginpkg.SourceProject, Dir: "/fixture/provider"},
		Transport:   timeoutGateTransport{},
		State:       pluginpkg.StateActive,
		ActiveComps: map[string]bool{"gates": true},
	})
	return workergates.NewPluginGateRunnerAdapter(pluginpkg.NewProcessGateRouter(pluginpkg.NewComponentRouter(pm)))
}

// statusReadLifecycle exposes a task status the test can read back before and
// after dispatch, while delegating every other lifecycle operation.
type statusReadLifecycle struct {
	dispatch.DispatchLifecycle
	status string
}

func (l *statusReadLifecycle) Get(_ context.Context, taskID string) (*dispatch.DispatchTask, error) {
	return &dispatch.DispatchTask{ID: taskID, Title: "Opaque fixture", Status: l.status}, nil
}

func TestAdhocDispatchRefusesTimeoutShorterThanGateLimit(t *testing.T) {
	const required = 77 * time.Minute // slow_gate 75m + admission 1m + grace 1m
	for _, tc := range []struct {
		name    string
		timeout *time.Duration
		want    time.Duration
	}{
		{"explicit-short", durationPtr(45 * time.Minute), 45 * time.Minute},
		{"default-short", nil, dispatch.DefaultExecutionTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, engine, policy := rangedFixture(t, gateTimeoutWorkflow, &fullRangeBaselineGates{})
			status := &statusReadLifecycle{DispatchLifecycle: policy, status: "todo"}
			deps.Hydration.Lifecycle = status
			deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
			input := taskInput()
			input.RunTimeout = tc.timeout
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), input)
			if err == nil {
				t.Fatal("dispatch accepted a timeout below the gate minimum")
			}
			d := dispatch.DiagnoseAdhoc(out, err)
			if d == nil || d.ErrorKind != dispatch.ErrorKindAdhocDispatchTimeoutBelowGateLimit {
				t.Fatalf("diagnostic=%+v err=%v", d, err)
			}
			if d.Cause == "" || d.NextStep == "" {
				t.Fatalf("diagnostic missing cause/next step: %+v", d)
			}
			if !strings.Contains(d.Cause, "run timeout") || !strings.Contains(d.NextStep, "--timeout") || !strings.Contains(d.NextStep, "minimum") {
				t.Fatalf("diagnostic cause/next step missing guidance: %+v", d)
			}
			for _, want := range []string{"slow_gate", required.String(), tc.want.String()} {
				if !strings.Contains(err.Error(), want) && !strings.Contains(d.Message, want) {
					t.Errorf("refusal %q lacks %q", err.Error(), want)
				}
			}
			if len(policy.calls) != 0 || len(engine.roots) != 0 || policy.current != "alpha" {
				t.Fatalf("refusal had effects: calls=%v roots=%d state=%s", policy.calls, len(engine.roots), policy.current)
			}
			task, getErr := status.Get(t.Context(), "item")
			if getErr != nil || task == nil || task.Status != "todo" {
				t.Fatalf("refused dispatch changed task status: task=%+v err=%v", task, getErr)
			}
		})
	}
	t.Run("at-limit-admitted", func(t *testing.T) {
		deps, engine, policy := rangedFixture(t, gateTimeoutWorkflow, &fullRangeBaselineGates{})
		deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
		input := taskInput()
		limit := required
		input.RunTimeout = &limit
		prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatalf("at-limit timeout refused: %v", err)
		}
		prepared.FinalizeSession(t.Context())
		if input.RunTimeout == nil || *input.RunTimeout != required || len(policy.calls) != 0 || len(engine.roots) != 0 || policy.current != "alpha" {
			t.Fatalf("admission changed input or had effects: %v calls=%v roots=%d", input.RunTimeout, policy.calls, len(engine.roots))
		}
	})
	t.Run("default-at-limit-admitted", func(t *testing.T) {
		deps, _, policy := rangedFixture(t, gateTimeoutWorkflow, &fullRangeBaselineGates{})
		deps.GateContextValidator = gateTimeoutAdapter(t, 20*time.Minute)
		prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), taskInput(), dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatalf("default timeout within 30m refused: %v", err)
		}
		prepared.FinalizeSession(t.Context())
		if len(policy.calls) != 0 || policy.current != "alpha" {
			t.Fatalf("admission had effects: calls=%v state=%s", policy.calls, policy.current)
		}
	})
}
