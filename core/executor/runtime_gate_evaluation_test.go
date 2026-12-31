package executor

import (
	"testing"

	"wefthq.dev/weft/core/gate"
)

func TestFlatGateReasonAudit(t *testing.T) {
	for _, passed := range []bool{false, true} {
		lease := newTestLease()
		lease.Contract.GateNames = []string{"one", "two"}
		lease.Contract.RevisionBudget = 0
		source := &unavailableTaskSource{}
		runner := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{}, &stubGateRunner{
			results: []gate.RunResult{{Accepted: passed, Reason: "fixture verdict"}},
		}, source)
		_ = runner.Run(t.Context())
		if len(source.records) != 1 {
			t.Fatalf("expected one audit, got %+v", source.records)
		}
		record := source.records[0]
		if record.GateReason != "fixture verdict" || record.GateName != "one,two" || record.Passed != passed || record.SchemaVersion != 2 {
			t.Fatalf("flat verdict: %+v", record)
		}
	}
}

func TestNoVerdictClearsGateReason(t *testing.T) {
	record := GateEvaluationRecord{GateReason: "old verdict"}
	record.MarkError(nil)
	if record.GateReason != "" {
		t.Fatalf("error retained reason: %+v", record)
	}
	record.GateReason = "old verdict"
	record.MarkUnavailable(UnavailableDisposition{Reason: "transport_failure"}, nil)
	if record.GateReason != "" || record.UnavailableReason != "transport_failure" {
		t.Fatalf("unavailable audit: %+v", record)
	}
}

func TestFlatGateEvaluation_EffortRoundTrip(t *testing.T) {
	for _, effort := range []string{"", "high", "none"} {
		lease := newTestLease()
		lease.RequiredEngine = "fixture"
		lease.Contract.ExecutorDefaults = ExecutionSettingsSnapshot{lease.RequiredEngine: {Options: map[string]string{"effort": effort}}}
		lease.Contract.GateNames = []string{"check"}
		source := &unavailableTaskSource{}
		runner := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}, source)
		if err := runner.Run(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(source.records) != 1 || source.records[0].Effort != effort {
			t.Fatalf("expected %q: %+v", effort, source.records)
		}
	}
}
