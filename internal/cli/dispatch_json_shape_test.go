package cli

import (
	"bytes"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestDispatchJSONTasklessPromptGateRoster pins the JSON shape of a taskless
// prompt run: the correlation fields stay, and the gate roster that actually
// ran (name and verdict per gate) plus the finalizer terminal report are present.
func TestDispatchJSONTasklessPromptGateRoster(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())

	gateEvent := func(name, outcome string) executor.EventReceipt {
		payload, err := json.Marshal(executor.GateEvaluationRecord{
			SchemaVersion: 1, EvaluationID: "eval-" + name,
			GateName: name, Outcome: outcome, PolicyAction: "none",
		})
		if err != nil {
			t.Fatal(err)
		}
		return executor.EventReceipt{Accepted: true, Event: &executor.RunEvent{Kind: "gate_evaluation", Payload: payload}}
	}
	result := dispatch.DispatchOutcome{
		RunID:        "taskless-prompt-run",
		AdmissionKey: "taskless-admission",
		Observation: &worker.RunObservation{
			Mode:             "workflow",
			GateNames:        []string{"alpha", "beta"},
			GateRosterSource: "evaluations",
			Terminal:         executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true},
			Events:           []executor.EventReceipt{gateEvent("alpha", executor.GateEvaluationOutcomePassed), gateEvent("beta", executor.GateEvaluationOutcomeRejected)},
		},
		Result: &dispatch.ResultReference{RepositoryLocator: "fixture-repository", RefName: "refs/heads/fixture", BaseCommit: "fixture-base", HeadCommit: "fixture-head"},
	}

	var out bytes.Buffer
	if err := renderDispatchJSON(&out, result, nil); err != nil {
		t.Fatalf("render json: %v", err)
	}
	var object struct {
		Outcome          string `json:"outcome"`
		ExitCode         int    `json:"exit_code"`
		Placement        string `json:"placement"`
		RunID            string `json:"run_id"`
		ProviderTerminal string `json:"provider_terminal"`
		ReportKind       string `json:"report_kind"`
		GateRosterSource string `json:"gate_roster_source"`
		Gates            []struct {
			Name    string `json:"name"`
			Verdict string `json:"verdict"`
		} `json:"gates"`
	}
	if err := json.Unmarshal(out.Bytes(), &object); err != nil {
		t.Fatalf("decode json %q: %v", out.String(), err)
	}
	if object.Outcome != "completed" || object.ExitCode != 0 || object.Placement != "adhoc" || object.RunID != result.RunID {
		t.Fatalf("correlation fields changed: %+v", object)
	}
	if object.ProviderTerminal != "confirmed" || object.ReportKind != string(executor.TerminalReportComplete) {
		t.Fatalf("finalizer terminal report missing: %+v", object)
	}
	if object.GateRosterSource != "evaluations" {
		t.Fatalf("gate roster source missing: %+v", object)
	}
	want := []struct{ Name, Verdict string }{{"alpha", executor.GateEvaluationOutcomePassed}, {"beta", executor.GateEvaluationOutcomeRejected}}
	if len(object.Gates) != len(want) {
		t.Fatalf("gate roster=%+v; want %+v", object.Gates, want)
	}
	for i, entry := range want {
		if object.Gates[i].Name != entry.Name || object.Gates[i].Verdict != entry.Verdict {
			t.Fatalf("gate roster[%d]=%+v; want %+v", i, object.Gates[i], entry)
		}
	}
}

// TestDispatchJSONFlatPromptGateRoster pins that a flat (no-workflow) taskless
// prompt still discloses its contract gate roster by name even though the flat
// runner records one aggregate verdict.
func TestDispatchJSONFlatPromptGateRoster(t *testing.T) {
	result := dispatch.DispatchOutcome{
		RunID: "flat-taskless-run",
		Observation: &worker.RunObservation{
			Mode:             "no-workflow",
			GateNames:        []string{"fixture_check"},
			GateRosterSource: "contract",
			Terminal:         executor.TerminalReceipt{Kind: executor.TerminalReportComplete, Attempted: true, Confirmed: true},
		},
		Result: &dispatch.ResultReference{RepositoryLocator: "fixture-repository", RefName: "refs/heads/fixture", BaseCommit: "fixture-base", HeadCommit: "fixture-head"},
	}
	var out bytes.Buffer
	if err := renderDispatchJSON(&out, result, nil); err != nil {
		t.Fatalf("render json: %v", err)
	}
	var object struct {
		GateRosterSource string `json:"gate_roster_source"`
		Gates            []struct {
			Name    string `json:"name"`
			Verdict string `json:"verdict"`
		} `json:"gates"`
	}
	if err := json.Unmarshal(out.Bytes(), &object); err != nil {
		t.Fatalf("decode json %q: %v", out.String(), err)
	}
	if object.GateRosterSource != "contract" {
		t.Fatalf("gate roster source=%q; want contract", object.GateRosterSource)
	}
	if len(object.Gates) != 1 || object.Gates[0].Name != "fixture_check" {
		t.Fatalf("flat gate roster=%+v; want [fixture_check]", object.Gates)
	}
}
