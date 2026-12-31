//go:build unix

package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
)

// Reject the review after verification passes. Count only actual RPCs,
// independently of the worker audit for a refused start.
type reviewTransport struct {
	timeoutGateTransport
	calls int
}

func (tr *reviewTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	if req.Method != "evaluate" {
		return tr.timeoutGateTransport.Send(ctx, req)
	}
	var params struct {
		Gate string `json:"gate_name"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, err
	}
	tr.calls++
	if params.Gate == "slow_gate" && tr.calls == 2 {
		return &plugin.Response{Result: json.RawMessage(`{"passed":false,"gate_name":"slow_gate","violations":[{"type":"finding","description":"revise","severity":"HIGH"}]}`)}, nil
	}
	raw, err := json.Marshal(map[string]any{"passed": true, "gate_name": params.Gate, "violations": []any{}})
	return &plugin.Response{Result: raw}, err
}

type delayedTurn struct {
	*adhoctest.Engine
	turn  int
	delay time.Duration
}

func (e *delayedTurn) Execute(ctx context.Context, lease coreexecutor.TaskLease, ws *coreexecutor.Workspace) (gate.StageOutput, error) {
	if len(e.Roots())+1 == e.turn {
		select {
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		case <-time.After(e.delay):
		}
	}
	return e.Engine.Execute(ctx, lease, ws)
}

func TestAdhocRunTimeoutCoversGateReevaluation(t *testing.T) {
	const wf = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform, prompt_template: alpha work}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: omega}, gate: verification, auto: true}
 - {transition: {from: alpha, to: omega}, gate: slow_gate, auto: true}
gates: {verification: {}, slow_gate: {}}
`
	for _, tc := range []struct {
		name  string
		turn  int
		delay time.Duration
		calls int
	}{
		{"revision", 2, 17 * time.Second, 2},
		{"control", 0, 0, 4},
		{"omitted", 1, dispatch.AdhocDerivedTimeoutMargin + 5*time.Second, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The gate budget is evaluated against the run deadline, so the
			// deliberate delay before re-evaluation must advance a controlled
			// clock rather than spend minutes of wall time.
			synctest.Test(t, func(t *testing.T) {
				tr := &reviewTransport{}
				adapter := timeoutAdapter(t, 75*time.Minute, time.Minute, tr)
				deps, engine, policy := adhoctest.Ranged(t, wf, adapter)
				deps.GateContextValidator = adapter
				caps := deps.Adhoc.Capabilities.(runcomposition.Capabilities)
				caps.GateContexts = adapter
				deps.Adhoc.Capabilities = caps
				delayed := &delayedTurn{engine, tc.turn, tc.delay}
				deps.Adhoc.EngineFactory = func(string) (coreexecutor.RuntimeEngine, error) { return delayed, nil }
				input := taskInput()
				required := transport.GateRequestLimit(75 * time.Minute)
				limit := required + 15*time.Second
				if tc.turn == 0 {
					limit = 90 * time.Minute
				}
				if tc.turn != 1 {
					input.RunTimeout = &limit
				}
				start := time.Now()
				out, err := dispatch.NewService(deps).Dispatch(execproc.WithProcessIdentityProbe(t.Context(), adhoctest.SnapshotDrainProbe{}), input)
				status, code := dispatch.ClassifyOutcome(out, err)
				d := dispatch.DiagnoseAdhoc(out, err)
				t.Logf("elapsed=%s engines=%d evaluations=%d effects=%v run_timeout=%+v outcome=%s exit_code=%d diagnostic=%+v err=%v", time.Since(start), len(engine.Roots()), tr.calls, policy.Calls, out.RunTimeout, status, code, d, err)
				if tr.calls != tc.calls {
					t.Fatalf("expected %d requests", tc.calls)
				}
				if tc.turn == 0 {
					if err != nil || status != "completed" {
						t.Fatal("expected success")
					}
					return
				}
				if len(engine.Roots()) != tc.turn || status != "failed" || code != 5 || d == nil || d.ReasonCode != coreexecutor.GateRunBudgetReason {
					t.Fatal("missing gate run budget diagnosis")
				}
				var budget *coreexecutor.GateRunBudgetError
				if !errors.As(err, &budget) || budget.Gate != "verification" || budget.Remaining <= 0 || budget.Remaining >= required || budget.Required != required {
					t.Fatalf("budget=%+v", budget)
				}
				if tc.turn == 1 {
					limit = required + dispatch.AdhocDerivedTimeoutMargin
					if out.RunTimeout == nil || out.RunTimeout.Source != "derived_from_gate" || out.RunTimeout.Effective != limit.String() {
						t.Fatalf("default=%+v", out.RunTimeout)
					}
				}
				if budget.Effective != limit {
					t.Fatalf("effective=%s want %s", budget.Effective, limit)
				}
				var last coreexecutor.GateEvaluationRecord
				for _, r := range out.Observation.Events {
					if r.Accepted && r.Event != nil && r.Event.Kind == "gate_evaluation" {
						if err := json.Unmarshal(r.Event.Payload, &last); err != nil {
							t.Fatal(err)
						}
					}
				}
				if last.GateName != "verification" || last.Attempt != tc.turn || last.Outcome != coreexecutor.GateEvaluationOutcomeError {
					t.Fatalf("last audit=%+v", last)
				}
				layout, layoutErr := deps.Adhoc.RuntimeInputs.Layout()
				if layoutErr != nil {
					t.Fatal(layoutErr)
				}
				saved, readErr := dispatch.ReadRunOutcome(layout, policy.Root, policy.Root, out.RunID, nil)
				if readErr != nil || saved == nil || saved.Diagnostic == nil || saved.Diagnostic.ReasonCode != d.ReasonCode || saved.Diagnostic.NextStep != d.NextStep {
					t.Fatalf("saved outcome=%+v err=%v", saved, readErr)
				}
			})
		})
	}
}
