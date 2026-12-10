package daemonproto

import (
	"wefthq.dev/weft/core/plugin/daemonproto"

	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestWorkflowStateFromDiagnosticPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		// The scheduler envelope also lacks required authority fields. Missing
		// traversal evidence must keep its established diagnostic precedence.
		{"scheduler_missing", `{"command":{"kind":"workflow_state","state":"in_progress"}}`},
		{"scheduler_null", `{"command":{"kind":"workflow_state","from":null,"state":"in_progress"}}`},
		{"lifecycle_missing", `{"id":"task","state":"in_progress"}`},
		{"lifecycle_null", `{"id":"task","from":null,"state":"in_progress"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if strings.HasPrefix(tc.name, "scheduler") {
				_, err = daemonproto.DecodeSchedulerLifecycleApplyParams(json.RawMessage(tc.raw))
			} else {
				_, err = daemonproto.DecodeLifecycleWorkflowStateParams(json.RawMessage(tc.raw))
			}
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || pe.Message != "workflow state requires from (empty only for run start)" {
				t.Fatalf("from diagnostic must precede generic required-field refusal: got %v", err)
			}
		})
	}
}

func TestWorkflowStateFromExplicitRunStart(t *testing.T) {
	if _, err := daemonproto.DecodeLifecycleWorkflowStateParams(json.RawMessage(`{"id":"task","from":"","state":"in_progress"}`)); err != nil {
		t.Fatal("explicit empty from must admit a run start", err)
	}
	a := schedulerWireAcquisition()
	from, state := "", "in_progress"
	command := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}
	digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, command)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: "entry", CommandDigest: digest, Command: command})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeSchedulerLifecycleApplyParams(raw); err != nil {
		t.Fatal("valid scheduler run start refused", err)
	}
	// Supplying from does not exempt an incomplete authority envelope.
	if _, err = daemonproto.DecodeSchedulerLifecycleApplyParams(json.RawMessage(`{"command":{"kind":"workflow_state","from":"","state":"in_progress"}}`)); err == nil {
		t.Fatal("explicit from bypassed generic required-field validation")
	}
	if _, err = daemonproto.DecodeSchedulerLifecycleApplyParams(json.RawMessage(`{"command":{"kind":"progress"}}`)); err == nil {
		t.Fatal("non-workflow command bypassed generic validation")
	}
}
