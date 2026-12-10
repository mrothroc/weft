package daemonproto

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func recoveryStatusFixture(t *testing.T) WorkerProcessDrainStatus {
	t.Helper()
	raw, err := os.ReadFile("conformancetest/testdata/process_recovery_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct{ Name, Payload string }
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	var record ProcessRecoveryRecord
	for _, v := range vectors {
		if v.Name == "recovery" {
			if err := json.Unmarshal([]byte(v.Payload), &record); err != nil {
				t.Fatal(err)
			}
		}
	}
	if record.Digest == "" {
		t.Fatal("missing recovery fixture")
	}
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	return WorkerProcessDrainStatus{Provider: "provider", TaskID: "task", LeaseID: strings.Repeat("a", 64), HoldID: "hold", HoldRevision: 1, State: "held_unknown", ObservedAt: now, HeldAt: &now, ExecutionCorrelation: "unavailable", Drain: &ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{*record.Launches[0].Evidence}}, Recovery: &record, PendingCensusID: "11111111-1111-4111-8111-111111111111"}
}

func TestProcessRecoveryStatusCodec(t *testing.T) {
	status := recoveryStatusFixture(t)
	raw := releaseJSON(t, status)
	got, err := DecodeWorkerProcessDrainStatus(raw)
	if err != nil || !reflect.DeepEqual(got, status) {
		t.Fatalf("valid recovery status: %v", err)
	}
	for _, mutate := range []func(*WorkerProcessDrainStatus){
		func(s *WorkerProcessDrainStatus) { s.Recovery.Digest = strings.Repeat("b", 64) },
		func(s *WorkerProcessDrainStatus) { s.Recovery.Version = 0 },
		func(s *WorkerProcessDrainStatus) { s.Recovery = nil },
		func(s *WorkerProcessDrainStatus) { s.PendingCensusID = "bad" },
		func(s *WorkerProcessDrainStatus) {
			s.State = "legacy_unproven_settle"
			s.HeldAt = nil
			s.HoldID = ""
			s.HoldRevision = 0
			s.ExecutionCorrelation = "available"
			s.ExecutionID = "execution"
		},
	} {
		bad := recoveryStatusFixture(t)
		mutate(&bad)
		if _, err := DecodeWorkerProcessDrainStatus(releaseJSON(t, bad)); err == nil {
			t.Fatal("accepted invalid recovery status")
		}
	}
	for _, key := range []string{"recovery", "pending_census_id"} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields[key] = json.RawMessage("null")
		if _, err := DecodeWorkerProcessDrainStatus(releaseJSON(t, fields)); err == nil {
			t.Fatal("accepted null recovery member")
		}
	}
	status.Recovery, status.PendingCensusID = nil, ""
	if _, err := DecodeWorkerProcessDrainStatus(releaseJSON(t, status)); err != nil {
		t.Fatalf("historical hold without recovery record: %v", err)
	}
}

func TestProcessRecoveryStatusPins(t *testing.T) {
	typ := reflect.TypeOf(WorkerProcessDrainStatus{})
	for _, tc := range []struct {
		field, tag string
		typ        reflect.Type
	}{
		{"Recovery", "recovery,omitempty", reflect.TypeOf((*ProcessRecoveryRecord)(nil))},
		{"PendingCensusID", "pending_census_id,omitempty", reflect.TypeOf("")},
	} {
		field, ok := typ.FieldByName(tc.field)
		if !ok || field.Type != tc.typ || field.Tag.Get("json") != tc.tag {
			t.Errorf("status field %s changed", tc.field)
		}
	}
}
