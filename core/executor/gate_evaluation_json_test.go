package executor

import (
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/gate"
)

func TestGateEvaluationJSON(t *testing.T) {
	b, err := json.Marshal(GateEvaluationRecord{TaskID: "task", GateName: "gate"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal(b, &fields)
	if fields["task_id"] != "task" || fields["gate_name"] != "gate" {
		t.Fatalf("noncanonical JSON: %s", b)
	}
}
func TestLegacyUntaggedJSONMatching(t *testing.T) {
	var old struct {
		TaskID   string
		GateName string
		Engine   string
	}
	if err := json.Unmarshal([]byte(`{"task_id":"task","gate_name":"gate","engine":"engine"}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.TaskID != "" || old.GateName != "" || old.Engine != "engine" {
		t.Fatalf("unexpected matching: %+v", old)
	}
	t.Log("case folding does not remove underscores: task_id and gate_name DO NOT decode into untagged TaskID and GateName")
}

func TestGateErrorJSONRoundTrip(t *testing.T) {
	raw := []byte(`{"outcome":"error","passed":false,"error_class":"malformed_evidence","diagnostic":"script_path required"}`)
	var record GateEvaluationRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	_ = json.Unmarshal(got, &fields)
	if fields["error_class"] != "malformed_evidence" || fields["diagnostic"] != "script_path required" || fields["outcome"] != "error" || fields["passed"] != false {
		t.Fatalf("error fields lost: %s", got)
	}
}

func TestMarkErrorClearsVerdict(t *testing.T) {
	record := GateEvaluationRecord{Outcome: "passed", Passed: true, PolicyAction: "pass", UnavailableReason: "provider_error", UnavailabilityClass: "unavailable", Violations: []gate.Violation{{Description: "old verdict"}}}
	marker, ok := any(&record).(interface{ MarkError(error) })
	if !ok {
		t.Fatal("shared MarkError contract missing")
	}
	marker.MarkError(errors.New("invalid result"))
	if record.Outcome != "error" || record.Passed || record.PolicyAction != "none" || record.UnavailableReason != "" || record.UnavailabilityClass != "" || len(record.Violations) != 0 || record.Diagnostic != "invalid result" {
		t.Fatalf("stale verdict: %+v", record)
	}
}
