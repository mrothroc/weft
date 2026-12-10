package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// These tests pin ADR 0021 clauses whose code conformed with no test watching it.

// TestADR0021RequiredControlEvidenceMustBeHostObserved pins "setting the string
// alone grants nothing": a required control event whose evidence level is
// anything but host-observed is refused before the physical port is touched.
func TestADR0021RequiredControlEvidenceMustBeHostObserved(t *testing.T) {
	binding := eventTestBinding()
	ctx := WithLeaseBinding(t.Context(), binding)
	event := func(kind, level string) RunEvent {
		return RunEvent{SchemaVersion: 1, RunID: binding.Run.RunID, Attempt: binding.Run.Attempt, EventID: "e-" + kind + "-" + level, Producer: "host", Sequence: 1, LeaseGeneration: binding.Lease.Generation, Kind: kind, Timestamp: time.Now().UTC(), EvidenceLevel: level, Durability: RunEventDurability(kind), Payload: json.RawMessage(`{"requested":true}`)}
	}
	for _, level := range []string{"engine-reported", "runtime-attested", "HOST-OBSERVED", "host-observed ", "trusted"} {
		t.Run(level, func(t *testing.T) {
			source := &stubTaskSource{}
			sink := NewLegacyEventSink(binding, LegacyEventPorts{Source: source})
			receipt, err := sink.Deliver(ctx, event("lease_ack", level))
			if err == nil || err.Error() != "untrusted control evidence" {
				t.Fatalf("required control event at evidence level %q: want refusal, got %v", level, err)
			}
			if receipt.Accepted || source.acked {
				t.Fatalf("refused control event reached the port: receipt=%+v acked=%t", receipt, source.acked)
			}
		})
	}
	t.Run("host-observed is delivered", func(t *testing.T) {
		source := &stubTaskSource{}
		sink := NewLegacyEventSink(binding, LegacyEventPorts{Source: source})
		receipt, err := sink.Deliver(ctx, event("lease_ack", "host-observed"))
		if err != nil || !receipt.Accepted || !source.acked {
			t.Fatalf("host-observed control event: err=%v receipt=%+v acked=%t", err, receipt, source.acked)
		}
	})
	t.Run("best-effort telemetry keeps its level", func(t *testing.T) {
		sink := NewLegacyEventSink(binding, LegacyEventPorts{Source: &stubTaskSource{}})
		const kind = "engine-note"
		if RunEventDurability(kind) != "best-effort" {
			t.Fatalf("fixture kind %q is not best-effort", kind)
		}
		if _, err := sink.Deliver(ctx, event(kind, "engine-reported")); err != nil {
			t.Fatalf("the trust predicate must gate required events only: %v", err)
		}
	})
}

func adr0021TerminalEvents(t *testing.T, sink *eventTestSink) []map[string]any {
	t.Helper()
	sink.mu.Lock()
	defer sink.mu.Unlock()
	var out []map[string]any
	for _, e := range sink.events {
		if e.Kind != "terminal_outcome" {
			continue
		}
		var payload map[string]any
		if err := json.Unmarshal(e.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, payload)
	}
	return out
}

// TestADR0021WorkspaceResultCompleteNeedsValidatedReference pins the refusal of
// a Complete that carries no validated result reference, on both paths: a
// session that requires a workspace result, and a managed run whose candidate
// was never validated. Nothing may reach the sink in either case.
func TestADR0021WorkspaceResultCompleteNeedsValidatedReference(t *testing.T) {
	binding := eventTestBinding()
	payload := TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true}}
	for _, tc := range []struct {
		name          string
		requireResult bool
		evidence      workspaceResultEvidence
		want          string
	}{
		{"result-required session, no reference", true, workspaceResultEvidence{}, "workspace-result Complete lacks validated result reference"},
		{"managed candidate, not validated", false, workspaceResultEvidence{candidate: &WorkspaceResultRef{Branch: "weft/run", HeadCommit: "head"}, candidateObserved: true}, "managed Complete lacks validated result reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &eventTestSink{}
			session, err := NewRunEventSession(binding, sink, 1, tc.requireResult)
			if err != nil {
				t.Fatal(err)
			}
			err = (&SinkTaskSource{session: session}).Complete(withPreparedRunEvent(t.Context(), payload, tc.evidence), binding.Lease.Token, payload.Result)
			var refusal *SinkDeliveryError
			if !errors.As(err, &refusal) || refusal.Kind != "terminal_outcome" || refusal.Durability != "required" || err.Error() != tc.want {
				t.Fatalf("want typed refusal %q, got %T %v", tc.want, err, err)
			}
			if events := adr0021TerminalEvents(t, sink); len(events) != 0 {
				t.Fatalf("refused Complete reached the sink: %v", events)
			}
		})
	}
	t.Run("validated reference is delivered", func(t *testing.T) {
		sink := &eventTestSink{}
		session, err := NewRunEventSession(binding, sink, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		valid := payload
		valid.Result.WorkspaceResultRef = &WorkspaceResultRef{RepositoryCommonDir: "/retained.git", Branch: "weft/run", HeadCommit: "head", BaseCommit: "base"}
		if err := (&SinkTaskSource{session: session}).Complete(withPreparedRunEvent(t.Context(), valid, workspaceResultEvidence{}), binding.Lease.Token, valid.Result); err != nil {
			t.Fatal(err)
		}
		events := adr0021TerminalEvents(t, sink)
		if len(events) != 1 || events[0]["result_validation"] != "validated" {
			t.Fatalf("validated Complete not delivered as validated: %v", events)
		}
	})
}

// TestADR0021NonSuccessTerminalRetainsCandidateReference pins that Fail and
// Escalate carry the candidate result reference together with the diagnosis
// of how far its validation got, instead of dropping it with the outcome.
func TestADR0021NonSuccessTerminalRetainsCandidateReference(t *testing.T) {
	binding := eventTestBinding()
	candidate := &WorkspaceResultRef{RepositoryCommonDir: "/retained.git", Branch: "weft/run", HeadCommit: "candidate-head", BaseCommit: "base"}
	for _, kind := range []TerminalReportKind{TerminalReportFail, TerminalReportEscalate} {
		for _, tc := range []struct {
			name           string
			evidence       workspaceResultEvidence
			validation     string
			dirty          bool
			observationErr string
		}{
			{"unvalidated", workspaceResultEvidence{candidate: candidate, observationError: "inspection refused"}, "unvalidated-candidate", false, "inspection refused"},
			{"observed dirty", workspaceResultEvidence{candidate: candidate, candidateObserved: true, candidateDirty: true}, "observed-committed-head", true, ""},
			{"observed clean", workspaceResultEvidence{candidate: candidate, candidateObserved: true}, "observed-committed-head", false, ""},
			{"validated", workspaceResultEvidence{candidate: candidate, candidateObserved: true, candidateValidated: true}, "validated", false, ""},
		} {
			t.Run(string(kind)+"/"+tc.name, func(t *testing.T) {
				sink := &eventTestSink{}
				session, err := NewRunEventSession(binding, sink, 1, true)
				if err != nil {
					t.Fatal(err)
				}
				source := &SinkTaskSource{session: session}
				payload := TerminalPayload{Kind: kind}
				var deliver func(context.Context) error
				if kind == TerminalReportFail {
					payload.Reason = "fixture failure"
					deliver = func(ctx context.Context) error { return source.Fail(ctx, binding.Lease.Token, payload.Reason) }
				} else {
					payload.Event = EscalationEvent{Reason: "fixture escalation"}
					deliver = func(ctx context.Context) error { return source.Escalate(ctx, binding.Lease.Token, payload.Event) }
				}
				if err := deliver(withPreparedRunEvent(t.Context(), payload, tc.evidence)); err != nil {
					t.Fatal(err)
				}
				events := adr0021TerminalEvents(t, sink)
				if len(events) != 1 {
					t.Fatalf("terminal events=%d", len(events))
				}
				got := events[0]
				ref, _ := got["result_reference"].(map[string]any)
				if ref["head_commit"] != candidate.HeadCommit || ref["ref_name"] != candidate.Branch || ref["repository_locator"] != candidate.RepositoryCommonDir || ref["base_commit"] != candidate.BaseCommit {
					t.Fatalf("candidate reference not retained: %v", got["result_reference"])
				}
				if got["result_validation"] != tc.validation {
					t.Fatalf("validation diagnosis=%v want %q", got["result_validation"], tc.validation)
				}
				dirty, _ := got["result_dirty"].(bool)
				observation, _ := got["result_observation_error"].(string)
				if dirty != tc.dirty || observation != tc.observationErr {
					t.Fatalf("diagnosis detail: dirty=%t want %t, observation_error=%q want %q", dirty, tc.dirty, observation, tc.observationErr)
				}
				if _, absent := got["result_absence_reason"]; absent {
					t.Fatalf("a retained candidate must not be reported absent: %v", got)
				}
			})
		}
	}
	t.Run("no candidate is reported absent", func(t *testing.T) {
		sink := &eventTestSink{}
		session, err := NewRunEventSession(binding, sink, 1, true)
		if err != nil {
			t.Fatal(err)
		}
		payload := TerminalPayload{Kind: TerminalReportFail, Reason: "fixture failure"}
		if err := (&SinkTaskSource{session: session}).Fail(withPreparedRunEvent(t.Context(), payload, workspaceResultEvidence{}), binding.Lease.Token, payload.Reason); err != nil {
			t.Fatal(err)
		}
		events := adr0021TerminalEvents(t, sink)
		if len(events) != 1 || events[0]["result_absence_reason"] != "no_workspace_result" || events[0]["result_reference"] != nil {
			t.Fatalf("absent result not named: %v", events)
		}
		if raw, _ := json.Marshal(events[0]); strings.Contains(string(raw), "result_validation") {
			t.Fatalf("an absent result carries no validation diagnosis: %s", raw)
		}
	})
}
