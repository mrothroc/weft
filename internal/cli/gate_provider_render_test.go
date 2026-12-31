//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreGate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli/workergates"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
)

type gateServingTransport struct{ response *plugin.Response }

func (t *gateServingTransport) Send(context.Context, *plugin.Request) (*plugin.Response, error) {
	return t.response, nil
}
func (t *gateServingTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (t *gateServingTransport) Close() error { return nil }

type gateServingLocal struct{}

func (gateServingLocal) RunLocal(_ context.Context, name string, _ coreGate.StageOutput) (*coreGate.GateResult, error) {
	return &coreGate.GateResult{Passed: true, GateName: name, Reason: "local pass"}, nil
}

// gateServingAdapter is a fake installed review provider plus the bundled
// weft-local local gate, the exact composition AC6 names.
func gateServingAdapter(t *testing.T) *workergates.PluginGateRunnerAdapter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fixture-review", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture-review", Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"review": {Enabled: true, Config: map[string]any{"review_kind_by_type": map[string][]string{"code_review": {"change"}}}},
		})}, Source: plugin.SourceProject},
		Transport:   &gateServingTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"code_review","violations":[]}`)}},
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"review": true},
	})
	adapter := workergates.NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
	adapter.RegisterLocalGateWithProvider("review_clean", "weft-local", gateServingLocal{})
	return adapter
}

// TestGateEvaluationLineNamesServingProvider proves each gate-evaluation text
// line names the plugin that served it, and the JSON outcome carries the same
// provider on each projected record.
func TestGateEvaluationLineNamesServingProvider(t *testing.T) {
	adapter := gateServingAdapter(t)
	result, err := adapter.RunGates(t.Context(), []string{"review_clean", "code_review"}, coreGate.StageOutput{Data: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	wantProvider := map[string]string{"review_clean": "weft-local", "code_review": "fixture-review"}
	wantLine := []string{
		`gate="review_clean" provider="weft-local"`,
		`gate="code_review" provider="fixture-review"`,
	}
	var receipts []executor.EventReceipt
	for i, gr := range result.Results {
		if got := gr.Provider; got != wantProvider[gr.GateName] {
			t.Fatalf("gate %q provider=%q, want %q", gr.GateName, got, wantProvider[gr.GateName])
		}
		record := executor.GateEvaluationRecord{SchemaVersion: 2, Effort: "high", GateName: gr.GateName, Outcome: executor.GateEvaluationOutcomePassed}
		record.ApplyVerdict(&coreGate.RunResult{Accepted: gr.Passed, Results: []coreGate.GateResult{gr}})
		payload, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		line, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: true})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(line, wantLine[i]) {
			t.Fatalf("gate line %q missing %q", line, wantLine[i])
		}
		receipts = append(receipts, executor.EventReceipt{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: payload}})
	}

	var out bytes.Buffer
	_ = renderDispatchJSON(&out, dispatch.DispatchOutcome{RunID: "run-fixture", Observation: &worker.RunObservation{Events: receipts}}, nil)
	var projected struct {
		GateEvaluations []struct {
			Effort   string `json:"effort"`
			GateName string `json:"gate_name"`
			Provider string `json:"provider"`
		} `json:"gate_evaluations"`
	}
	if err := json.Unmarshal(out.Bytes(), &projected); err != nil {
		t.Fatalf("decode JSON outcome: %v\n%s", err, out.String())
	}
	if len(projected.GateEvaluations) != 2 {
		t.Fatalf("gate_evaluations=%d, want 2:\n%s", len(projected.GateEvaluations), out.String())
	}
	for _, evaluation := range projected.GateEvaluations {
		if evaluation.Effort != "high" {
			t.Fatalf("lost effort: %s", out.String())
		}
		if got := evaluation.Provider; got != wantProvider[evaluation.GateName] {
			t.Fatalf("JSON gate %q provider=%q, want %q", evaluation.GateName, got, wantProvider[evaluation.GateName])
		}
	}
}

// TestGateEvaluationUnavailableProviderIsEmpty pins that an evaluation with no
// serving plugin prints provider="" explicitly in text and JSON.
func TestGateEvaluationUnavailableProviderIsEmpty(t *testing.T) {
	record := executor.GateEvaluationRecord{SchemaVersion: 1, GateName: "code_review", Outcome: executor.GateEvaluationOutcomeUnavailable}
	record.MarkUnavailable(executor.UnavailableDisposition{Reason: "provider_unavailable"}, nil)
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	line, err := dispatchEventText(dispatchDisplayEvent{event: executor.RunEvent{Kind: "gate_evaluation", Payload: payload}, confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, `provider=""`) {
		t.Fatalf("unavailable gate line missing explicit empty provider: %q", line)
	}
	var out bytes.Buffer
	_ = renderDispatchJSON(&out, dispatch.DispatchOutcome{RunID: "run-fixture", Observation: &worker.RunObservation{Events: []executor.EventReceipt{{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: payload}}}}}, nil)
	if strings.Contains(out.String(), `"effort"`) {
		t.Fatalf("unset effort leaked: %s", out.String())
	}
	if !strings.Contains(out.String(), `"provider":""`) {
		t.Fatalf("unavailable gate JSON missing explicit empty provider: %s", out.String())
	}
}

// TestGateDiagnosticNamesServingProvider extends AC6 to main's per-attempt
// gate_diagnostic line: the continued skip names the same serving plugin id in
// text and in the gate_diagnostics JSON array.
func TestGateDiagnosticNamesServingProvider(t *testing.T) {
	const reason = "AC not evaluated. No applicable check ran."
	record := executor.GateEvaluationRecord{
		GateName: "code_review", FromState: "work", ToState: "done", Attempt: 1,
		Outcome: executor.GateEvaluationOutcomeNotApplicable, PolicyAction: "continue", GateReason: reason,
		Provider: "fixture-review",
	}
	payload, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	result := dispatch.DispatchOutcome{
		Placement: "adhoc", RunID: "run-fixture",
		Result: &dispatch.ResultReference{RepositoryLocator: "/fixture", RefName: "fixture", BaseCommit: "base", HeadCommit: "head"},
		Observation: &worker.RunObservation{
			Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true},
			Events:   []executor.EventReceipt{{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: payload}}},
		},
	}
	var text bytes.Buffer
	if err := renderDispatchAs("text", &text, result, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text.String(), `gate_diagnostic="code_review" provider="fixture-review"`) {
		t.Fatalf("gate_diagnostic line missing the serving provider:\n%s", text.String())
	}
	var js bytes.Buffer
	if err := renderDispatchAs("json", &js, result, nil); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		GateDiagnostics []struct {
			GateName string `json:"gate_name"`
			Provider string `json:"provider"`
		} `json:"gate_diagnostics"`
	}
	if err := json.Unmarshal(js.Bytes(), &summary); err != nil {
		t.Fatalf("decode JSON outcome: %v\n%s", err, js.String())
	}
	if len(summary.GateDiagnostics) != 1 || summary.GateDiagnostics[0].GateName != "code_review" || summary.GateDiagnostics[0].Provider != "fixture-review" {
		t.Fatalf("gate_diagnostics JSON missing the serving provider:\n%s", js.String())
	}
}
