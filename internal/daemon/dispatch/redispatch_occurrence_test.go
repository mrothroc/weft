package dispatch_test

import (
	"encoding/json"
	"testing"
)

func TestRedispatchAdmissionKeyDeterministic(t *testing.T) {
	for _, ids := range [][2]string{{"task", "pause"}, {"task:pause", "next"}, {"task", "pause:next"}} {
		t.Run(ids[0]+"/"+ids[1], func(t *testing.T) {
			deps, probe := newRedispatchFixture(t)
			probe.taskID = ids[0]
			probe.escalationID = ids[1]
			first := prepareRedispatch(t, deps, "")
			out, err := first.Submit(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer first.FinalizeSession(t.Context())
			raw, _ := json.Marshal([]string{probe.taskID, probe.escalationID})
			if out.AdmissionKey != "redispatch:v1:"+string(raw) {
				t.Fatalf("operation key=%q want versioned tuple %s", out.AdmissionKey, raw)
			}
		})
	}
}
func TestRedispatchOccurrenceReplayReusesRun(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	first := prepareRedispatch(t, deps, "")
	out, err := first.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.FinalizeSession(t.Context())
	before := append([]string(nil), probe.effects...)
	replay := prepareRedispatch(t, deps, "")
	defer replay.FinalizeSession(t.Context())
	for _, effect := range probe.effects[len(before):] {
		if effect == "begin" || effect == "hydrate" || effect == "workflow" {
			t.Fatalf("replay repeated preparation effect %s", effect)
		}
	}
	again, err := replay.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out.RunID != again.RunID || out.AdmissionKey != again.AdmissionKey || out.SessionID != again.SessionID || !out.DispatchedAt.Equal(again.DispatchedAt) {
		t.Fatalf("identity changed: %+v -> %+v", out, again)
	}
	if len(probe.requests) != 1 {
		t.Fatalf("replay changed frozen request: %+v", probe.requests)
	}
}
func TestRedispatchNewEscalationCreatesNewRun(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	first := prepareRedispatch(t, deps, "")
	out, err := first.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer first.FinalizeSession(t.Context())
	probe.escalationID = "new-pause"
	deps.WorkSessionBeginner = &safetySessions{}
	probe.status = "paused"
	probe.receiptProvider().TerminalizeTransferred(probe.taskID)
	next := prepareRedispatch(t, deps, "")
	defer next.FinalizeSession(t.Context())
	again, err := next.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out.RunID == again.RunID || out.AdmissionKey == again.AdmissionKey {
		t.Fatalf("new escalation reused occurrence: %+v -> %+v", out, again)
	}
	if probe.requests[1].Run.PredecessorRunID != "previous-run" {
		t.Fatalf("predecessor lost: %+v", probe.requests[1].Run)
	}
}
func TestRedispatchSuppliedAdmissionKeyPreserved(t *testing.T) {
	deps, _ := newRedispatchFixture(t)
	p := prepareRedispatch(t, deps, "caller-operation")
	out, err := p.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if out.AdmissionKey != "caller-operation" {
		t.Fatalf("caller key changed: %q", out.AdmissionKey)
	}
	replay := prepareRedispatch(t, deps, "caller-operation")
	defer replay.FinalizeSession(t.Context())
	again, err := replay.Submit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if out.RunID != again.RunID {
		t.Fatal("caller-key retry minted another run")
	}
}
func TestRedispatchRequestUsesExistingAdmissionKeyOnly(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	p := prepareRedispatch(t, deps, "")
	defer p.FinalizeSession(t.Context())
	if _, err := p.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(probe.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["idempotency_key"]; ok {
		t.Fatal("new wire field added")
	}
	if string(fields["admission_key"]) == `""` || fields["run_admission"] == nil {
		t.Fatalf("admission facts missing: %s", raw)
	}
}
