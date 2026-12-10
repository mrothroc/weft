package executor

import (
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestFlatNotApplicableGateAudit(t *testing.T) {
	var skipped gate.GateResult
	if err := json.Unmarshal([]byte(`{"GateName":"fixture","Passed":false,"not_applicable":true,"reason":"no input"}`), &skipped); err != nil {
		t.Fatal(err)
	}
	run := &gate.RunResult{Accepted: true, Reason: "no input", Results: []gate.GateResult{skipped}}
	source := &unavailableTaskSource{}
	runtime := &RunnerRuntime{
		taskSource:  source,
		lease:       TaskLease{TaskID: "fixture", Contract: TaskContract{GateNames: []string{"fixture"}}},
		gateHistory: []gate.RunResult{*run},
	}
	if err := runtime.recordGateVerdict(t.Context(), run, 0); err != nil {
		t.Fatal(err)
	}
	if len(source.records) != 1 {
		t.Fatalf("want one aggregate audit: %+v", source.records)
	}
	if record := source.records[0]; record.Outcome != "not_applicable" || record.Passed || record.PolicyAction != "continue" {
		t.Errorf("want explicit applicability audit: %+v", record)
	}
	if disposition := runtime.buildMetrics().Disposition; disposition != "not_applicable" {
		t.Errorf("skip incorrectly contributes a verdict sample: %s", disposition)
	}
	source.recordErr = errors.New("refused receipt")
	var recovery *GateEvaluationRecoveryError
	if err := runtime.recordGateVerdict(t.Context(), run, 0); !errors.As(err, &recovery) {
		t.Errorf("audit refusal must block disposition: %v", err)
	}
}
