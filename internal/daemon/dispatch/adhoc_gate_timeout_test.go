//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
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

func (timeoutGateTransport) Send(_ context.Context, req *pluginpkg.Request) (*pluginpkg.Response, error) {
	if req.Method == "validate_binding" {
		var params struct {
			GateName string `json:"gate_name"`
		}
		_ = json.Unmarshal(req.Params, &params)
		raw, _ := json.Marshal(map[string]any{"gate_name": params.GateName, "valid": true})
		return &pluginpkg.Response{Result: raw}, nil
	}
	return &pluginpkg.Response{Result: []byte(`{"passed":true,"gate_name":"verification","violations":[]}`)}, nil
}
func (timeoutGateTransport) Listen(context.Context) <-chan pluginpkg.Message {
	ch := make(chan pluginpkg.Message)
	close(ch)
	return ch
}
func (timeoutGateTransport) Close() error { return nil }

func gateTimeoutAdapter(t *testing.T, slow time.Duration) *workergates.PluginGateRunnerAdapter {
	return timeoutAdapter(t, 10*time.Minute, slow, timeoutGateTransport{})
}

func timeoutAdapter(t *testing.T, verification, slow time.Duration, tr pluginpkg.Transport) *workergates.PluginGateRunnerAdapter {
	t.Helper()
	m := &pluginpkg.Manifest{
		Name: "fixture-timeouts",
		Bundle: &pluginpkg.Bundle{Gates: []pluginpkg.BundleGate{
			{Name: "verification", EvaluationTimeout: verification.String()},
			{Name: "slow_gate", EvaluationTimeout: slow.String()},
		}},
	}
	pm := pluginpkg.NewPluginManager()
	pm.InsertTestPlugin("fixture-timeouts", &pluginpkg.ManagedPlugin{
		Discovered:  pluginpkg.DiscoveredPlugin{Manifest: m, Source: pluginpkg.SourceProject, Dir: "/fixture/provider"},
		Transport:   tr,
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

type timeoutPassGates struct{}

func (*timeoutPassGates) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}

func TestAdhocDispatchRefusesTimeoutShorterThanGateLimit(t *testing.T) {
	const required = 77 * time.Minute // slow_gate 75m + admission 1m + grace 1m
	t.Run("explicit-short", func(t *testing.T) {
		deps, engine, policy := adhoctest.Ranged(t, gateTimeoutWorkflow, &adhoctest.BaselineGates{})
		status := &statusReadLifecycle{DispatchLifecycle: policy, status: "todo"}
		deps.Hydration.Lifecycle = status
		deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
		input := taskInput()
		limit := 45 * time.Minute
		input.RunTimeout = &limit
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
		if !strings.Contains(d.Cause, "run timeout") || !strings.Contains(d.NextStep, "--timeout") || !strings.Contains(d.NextStep, "minimum") || !strings.Contains(d.NextStep, "omit") {
			t.Fatalf("diagnostic cause/next step missing guidance: %+v", d)
		}
		for _, want := range []string{"slow_gate", required.String(), limit.String()} {
			if !strings.Contains(err.Error(), want) && !strings.Contains(d.Message, want) {
				t.Errorf("refusal %q lacks %q", err.Error(), want)
			}
		}
		if len(policy.Calls) != 0 || len(engine.Roots()) != 0 || policy.Current != "alpha" {
			t.Fatalf("refusal had effects: calls=%v roots=%d state=%s", policy.Calls, len(engine.Roots()), policy.Current)
		}
		task, getErr := status.Get(t.Context(), "item")
		if getErr != nil || task == nil || task.Status != "todo" {
			t.Fatalf("refused dispatch changed task status: task=%+v err=%v", task, getErr)
		}
	})
	t.Run("default-derived-admitted", func(t *testing.T) {
		deps, engine, policy := adhoctest.Ranged(t, gateTimeoutWorkflow, &adhoctest.BaselineGates{})
		deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
		input := taskInput()
		prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatalf("default timeout was refused instead of deriving from the gate: %v", err)
		}
		prepared.FinalizeSession(t.Context())
		if input.RunTimeout != nil || len(policy.Calls) != 0 || len(engine.Roots()) != 0 || policy.Current != "alpha" {
			t.Fatalf("default admission changed input or had effects: %v calls=%v roots=%d", input.RunTimeout, policy.Calls, len(engine.Roots()))
		}
	})
	t.Run("at-limit-admitted", func(t *testing.T) {
		deps, engine, policy := adhoctest.Ranged(t, gateTimeoutWorkflow, &adhoctest.BaselineGates{})
		deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
		input := taskInput()
		limit := required
		input.RunTimeout = &limit
		prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatalf("at-limit timeout refused: %v", err)
		}
		prepared.FinalizeSession(t.Context())
		if input.RunTimeout == nil || *input.RunTimeout != required || len(policy.Calls) != 0 || len(engine.Roots()) != 0 || policy.Current != "alpha" {
			t.Fatalf("admission changed input or had effects: %v calls=%v roots=%d", input.RunTimeout, policy.Calls, len(engine.Roots()))
		}
	})
	t.Run("default-at-limit-admitted", func(t *testing.T) {
		deps, _, policy := adhoctest.Ranged(t, gateTimeoutWorkflow, &adhoctest.BaselineGates{})
		deps.GateContextValidator = gateTimeoutAdapter(t, 20*time.Minute)
		prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), taskInput(), dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatalf("default timeout within 30m refused: %v", err)
		}
		prepared.FinalizeSession(t.Context())
		if len(policy.Calls) != 0 || policy.Current != "alpha" {
			t.Fatalf("admission had effects: calls=%v state=%s", policy.Calls, policy.Current)
		}
	})
}

// artifactBoundaryGateTimeoutWorkflow starts in a work state whose artifact
// hook stops the preflight path walk before the verification gate later in the
// workflow, mirroring the stock software-engineering definition.
const artifactBoundaryGateTimeoutWorkflow = `process: {name: opaque-baseline}
initial: design
states:
 - name: design
   executor_action: design
   prompt_template: design work
   outputs:
     - {name: plan, path: .weft/artifacts/plan.md, media_type: text/markdown}
   artifact_hook: {version: 1, handler: design.store_review}
 - name: implement
   executor_action: implement
   prompt_template: implement work
 - name: omega
   terminal: true
   terminal_kind: success
transitions:
 - {from: design, to: [implement]}
 - {from: implement, to: [omega]}
gate_bindings:
 - {transition: {from: implement, to: omega}, gate: verification, auto: true}
gates: {verification: {}}
`

// bundledGateTimeoutAdapter uses the real staged bundled weft-local manifest,
// so the request limit comes from the same declaration source the shipped
// binary's worker gate context reads.
func bundledGateTimeoutAdapter(t *testing.T) *workergates.PluginGateRunnerAdapter {
	t.Helper()
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	discovered, err := pluginpkg.DiscoverEnabled(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("discover bundled plugins: %v", err)
	}
	var bundled *pluginpkg.DiscoveredPlugin
	for i := range discovered {
		if discovered[i].Manifest != nil && discovered[i].Manifest.Name == "weft-local" {
			bundled = &discovered[i]
			break
		}
	}
	if bundled == nil {
		t.Fatal("bundled weft-local plugin was not discovered")
	}
	pm := pluginpkg.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &pluginpkg.ManagedPlugin{
		Discovered:  *bundled,
		Transport:   timeoutGateTransport{},
		State:       pluginpkg.StateActive,
		ActiveComps: map[string]bool{"gates": true},
	})
	return workergates.NewPluginGateRunnerAdapter(pluginpkg.NewProcessGateRouter(pluginpkg.NewComponentRouter(pm)))
}

func TestAdhocDispatchDerivesTimeoutPastArtifactHook(t *testing.T) {
	const required = 77 * time.Minute // bundled verification 1h15m + admission 1m + grace 1m
	want := required + dispatch.AdhocDerivedTimeoutMargin
	t.Run("explicit-short-refused", func(t *testing.T) {
		deps, engine, policy := adhoctest.Ranged(t, artifactBoundaryGateTimeoutWorkflow, &timeoutPassGates{})
		policy.Current = "design"
		status := &statusReadLifecycle{DispatchLifecycle: policy, status: "todo"}
		deps.Hydration.Lifecycle = status
		deps.Adhoc.ExecutionSettingsVersion = coreexecutor.ExecutionSettingsVersion
		deps.GateContextValidator = bundledGateTimeoutAdapter(t)
		input := taskInput()
		limit := 45 * time.Minute
		input.RunTimeout = &limit
		out, err := dispatch.NewService(deps).Dispatch(t.Context(), input)
		if err == nil {
			t.Fatal("dispatch accepted a timeout below a gate hidden behind an artifact hook")
		}
		d := dispatch.DiagnoseAdhoc(out, err)
		if d == nil || d.ErrorKind != dispatch.ErrorKindAdhocDispatchTimeoutBelowGateLimit {
			t.Fatalf("diagnostic=%+v err=%v", d, err)
		}
		if !strings.Contains(d.Cause, "run timeout") || !strings.Contains(d.NextStep, "--timeout") || !strings.Contains(d.NextStep, "minimum") || !strings.Contains(d.NextStep, "omit") {
			t.Fatalf("diagnostic missing guidance: %+v", d)
		}
		for _, want := range []string{"verification", required.String(), limit.String()} {
			if !strings.Contains(err.Error(), want) && !strings.Contains(d.Message, want) {
				t.Errorf("refusal %q lacks %q", err.Error(), want)
			}
		}
		if len(policy.Calls) != 0 || len(engine.Roots()) != 0 || policy.Current != "design" {
			t.Fatalf("refusal had effects: calls=%v roots=%d state=%s", policy.Calls, len(engine.Roots()), policy.Current)
		}
		task, getErr := status.Get(t.Context(), "item")
		if getErr != nil || task == nil || task.Status != "todo" {
			t.Fatalf("refused dispatch changed task status: task=%+v err=%v", task, getErr)
		}
	})
	t.Run("default-derived-admitted", func(t *testing.T) {
		deps, _, policy := adhoctest.Ranged(t, artifactBoundaryGateTimeoutWorkflow, &timeoutPassGates{})
		policy.Current = "design"
		deps.Adhoc.ExecutionSettingsVersion = coreexecutor.ExecutionSettingsVersion
		deps.GateContextValidator = bundledGateTimeoutAdapter(t)
		var captured time.Duration
		deps.Adhoc.WrapRunOnce = func(dispatch.RunOnceFunc) dispatch.RunOnceFunc {
			return func(_ context.Context, in worker.RunInput) (worker.RunObservation, error) {
				captured = in.RunTimeout
				return worker.RunObservation{RunID: in.Lease.Run.RunID, Attempt: in.Lease.Run.Attempt}, context.Canceled
			}
		}
		out, err := dispatch.NewService(deps).Dispatch(t.Context(), taskInput())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("default dispatch returned %v, want captured run cancellation", err)
		}
		if captured != want {
			t.Fatalf("RunInput.RunTimeout = %s, want derived %s", captured, want)
		}
		if out.RunTimeout == nil || out.RunTimeout.Effective != want.String() || out.RunTimeout.Gate != "verification" || out.RunTimeout.Required != required.String() || out.RunTimeout.Source != "derived_from_gate" {
			t.Fatalf("reported run timeout = %+v, want effective=%s gate=verification required=%s source=derived_from_gate", out.RunTimeout, want, required)
		}
	})
}

func TestAdhocDispatchDerivesDefaultTimeoutFromGateLimit(t *testing.T) {
	ctx := execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{})
	const required = 77 * time.Minute // slow_gate 75m + admission 1m + grace 1m
	want := required + dispatch.AdhocDerivedTimeoutMargin
	deps, _, _ := adhoctest.Ranged(t, gateTimeoutWorkflow, &timeoutPassGates{})
	deps.GateContextValidator = gateTimeoutAdapter(t, 75*time.Minute)
	var captured time.Duration
	deps.Adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			captured = in.RunTimeout
			return next(ctx, in)
		}
	}
	out, err := dispatch.NewService(deps).Dispatch(ctx, taskInput())
	if err != nil {
		t.Fatalf("default dispatch failed: %v", err)
	}
	if captured != want {
		t.Fatalf("RunInput.RunTimeout = %s, want derived %s", captured, want)
	}
	if out.RunTimeout == nil {
		t.Fatalf("dispatch outcome omitted derived run timeout: %+v", out)
	}
	if out.RunTimeout.Effective != want.String() || out.RunTimeout.Gate != "slow_gate" || out.RunTimeout.Source != "derived_from_gate" {
		t.Fatalf("reported run timeout = %+v, want effective=%s gate=slow_gate source=derived_from_gate", out.RunTimeout, want)
	}
	if out.RunTimeout.Required != required.String() || out.RunTimeout.Margin != dispatch.AdhocDerivedTimeoutMargin.String() {
		t.Fatalf("reported run timeout components = %+v", out.RunTimeout)
	}
	// The configured fallback larger than the gate limit still wins.
	deps, _, _ = adhoctest.Ranged(t, gateTimeoutWorkflow, &timeoutPassGates{})
	deps.GateContextValidator = gateTimeoutAdapter(t, 20*time.Minute)
	fallback := 2 * time.Hour
	deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
		return dispatch.ConfigSnapshot{ExecutionTimeout: fallback}, nil
	}
	deps.Adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			captured = in.RunTimeout
			return next(ctx, in)
		}
	}
	out, err = dispatch.NewService(deps).Dispatch(ctx, taskInput())
	if err != nil {
		t.Fatalf("fallback-derived dispatch failed: %v", err)
	}
	wantFallback := fallback + dispatch.AdhocDerivedTimeoutMargin
	if captured != wantFallback || out.RunTimeout == nil || out.RunTimeout.Effective != wantFallback.String() || out.RunTimeout.Source != "configured_fallback" || out.RunTimeout.Gate != "" {
		t.Fatalf("fallback-derived timeout captured=%s reported=%+v want=%s", captured, out.RunTimeout, wantFallback)
	}
}
