package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

type legacyProjectionSource struct {
	stubTaskSource
	payload TerminalPayload
}

func (s *legacyProjectionSource) Complete(_ context.Context, _ string, result RunResult) error {
	s.payload = TerminalPayload{Kind: TerminalReportComplete, Result: result}
	return nil
}
func (s *legacyProjectionSource) Fail(_ context.Context, _, reason string) error {
	s.payload = TerminalPayload{Kind: TerminalReportFail, Reason: reason}
	return nil
}
func (s *legacyProjectionSource) Escalate(_ context.Context, _ string, event EscalationEvent) error {
	s.payload = TerminalPayload{Kind: TerminalReportEscalate, Event: event}
	return nil
}

type legacyProjectionStore struct {
	CheckpointStore
	checkpoint GateCheckpoint
}

func (s *legacyProjectionStore) SaveCheckpoint(_ context.Context, cp GateCheckpoint) error {
	s.checkpoint = cp
	return nil
}

func TestLegacyTerminalCompletePayloadBytes(t *testing.T) {
	const resultJSON = `{"success":true,"gate_results":null,"duration":0,"revision_count":0,"metrics":{"gate_evaluations":0,"findings_count":0,"final_score":0,"disposition":""},"provider_metrics":{}}`
	const terminalJSON = `{"Kind":"complete","Result":` + resultJSON + `,"Reason":"","Event":{"task_id":"","reason":"","gate_history":null,"revision_count":0,"revision_budget":0,"task_spec":null}}`
	payload := TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true}}
	data, err := json.Marshal(payload)
	if err != nil || string(data) != terminalJSON {
		t.Fatalf("Complete payload bytes changed: %s (%v)", data, err)
	}

	source := &legacyProjectionSource{}
	sink := NewLegacyEventSink(eventTestBinding(), LegacyEventPorts{Source: source})
	ctx := withPreparedRunEvent(t.Context(), payload, workspaceResultEvidence{})
	event := RunEvent{Payload: json.RawMessage(terminalJSON[:len(terminalJSON)-1] + `,"result_reference":null,"result_absence_reason":"provider_reported"}`)}
	if err := sink.deliverTerminal(ctx, event); err != nil {
		t.Fatal(err)
	}
	data, err = json.Marshal(source.payload.Result)
	if err != nil || string(data) != resultJSON {
		t.Fatalf("projected worker_complete result bytes changed: %s (%v)", data, err)
	}
}

func TestLegacyEventSinkFrozenProjection(t *testing.T) {
	for _, shape := range []string{"nil", "empty_slices", "raw_bytes", "explicit_null", "canonical_key_order", "complete", "fail"} {
		t.Run(shape, func(t *testing.T) {
			payload := TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Reason: "fixture"}}
			switch shape {
			case "empty_slices":
				payload.Event.Options = []string{}
				payload.Event.GateHistory = []GateAttempt{{Findings: []string{}}}
			case "raw_bytes":
				payload.Event.TaskSpec = json.RawMessage("{ \"nested\": null, \"value\": 1 }")
				payload.Event.Metadata = map[string]string{"key": "original"}
			case "canonical_key_order":
				payload.Event.TaskSpec = json.RawMessage(fmt.Sprintf(`{"z":%d,"a":0}`, (1<<53)+1))
			case "explicit_null":
				payload.Event.TaskSpec = json.RawMessage("null")
			case "complete":
				payload = TerminalPayload{Kind: TerminalReportComplete, Result: RunResult{Success: true, Artifacts: []string{}}}
			case "fail":
				payload = TerminalPayload{Kind: TerminalReportFail, Reason: "fixture"}
			}
			source := &legacyProjectionSource{}
			sink := NewLegacyEventSink(eventTestBinding(), LegacyEventPorts{Source: source})
			ctx := withPreparedRunEvent(t.Context(), payload, workspaceResultEvidence{})
			data, err := json.Marshal(terminalEventPayload{TerminalPayload: payload})
			if err != nil {
				t.Fatal(err)
			}

			if shape == "canonical_key_order" {
				encoded, err := canonicalRunEventJSON(RunEvent{Payload: data})
				if err != nil {
					t.Fatal(err)
				}
				var event struct{ Payload json.RawMessage }
				if err := json.Unmarshal(encoded, &event); err != nil {
					t.Fatal(err)
				}
				data = event.Payload
			}
			if err := sink.deliverTerminal(ctx, RunEvent{Payload: data}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(source.payload, payload) {
				t.Fatalf("legacy terminal projection changed frozen operation shape (%s): task_spec_nil=%t want=%t", shape, source.payload.Event.TaskSpec == nil, payload.Event.TaskSpec == nil)
			}
			if shape == "raw_bytes" {
				source.payload.Event.TaskSpec[0] = '['
				source.payload.Event.Metadata["key"] = "changed"
				if payload.Event.TaskSpec[0] != '{' || payload.Event.Metadata["key"] != "original" {
					t.Fatal("legacy source mutated frozen capability")
				}
			}
			if shape == "canonical_key_order" {
				forged := payload
				forged.Event.TaskSpec = json.RawMessage(fmt.Sprintf(`{"a":0,"z":%d}`, 1<<53))
				data, err := json.Marshal(terminalEventPayload{TerminalPayload: forged})
				if err != nil {
					t.Fatal(err)
				}
				if err := sink.deliverTerminal(ctx, RunEvent{Payload: data}); err == nil {
					t.Fatal("canonical comparison admitted a changed large integer")
				}
			}
			forged := payload
			forged.Kind = TerminalReportFail
			forged.Reason = "forged"
			data, err = json.Marshal(terminalEventPayload{TerminalPayload: forged})
			if err != nil {
				t.Fatal(err)
			}
			if err := sink.deliverTerminal(ctx, RunEvent{Payload: data}); err == nil {
				t.Fatal("projection bypassed frozen operation validation")
			}
		})
	}
	t.Run("checkpoint_nil", func(t *testing.T) {
		binding := eventTestBinding()
		binding.TaskID = "checkpoint"
		store := &legacyProjectionStore{}
		sink := NewLegacyEventSink(binding, LegacyEventPorts{Checkpoints: store})
		cp := GateCheckpoint{TaskID: "checkpoint", StageOutput: nil}
		data, err := json.Marshal(cp)
		if err != nil {
			t.Fatal(err)
		}
		if err := sink.deliverCheckpoint(t.Context(), RunEvent{Kind: "checkpoint_save", Payload: data}); err != nil {
			t.Fatal(err)
		}
		cp.LeaseToken = binding.Lease.Token
		if !reflect.DeepEqual(store.checkpoint, cp) {
			t.Fatal("legacy checkpoint projection changed nil raw message or nil slice shape")
		}
	})
}

func TestLegacyEventSinkPreservesGateReason(t *testing.T) {
	binding := eventTestBinding()
	source := &unavailableTaskSource{}
	session, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{Source: source}), 1)
	if err != nil {
		t.Fatal(err)
	}
	record := GateEvaluationRecord{GateName: "check", Outcome: GateEvaluationOutcomeRejected, GateReason: "missing evidence"}
	if err := PersistGateEvaluation(t.Context(), NewSinkTaskSource(session, source), record, nil); err != nil {
		t.Fatal(err)
	}
	if len(source.records) != 1 || !reflect.DeepEqual(source.records[0], record) {
		t.Fatalf("audit delivery lost verdict data: %+v", source.records)
	}
}
