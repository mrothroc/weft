package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
)

func TestHandleRedispatchResolutionFailureShowsAcceptedOutcome(t *testing.T) {
	h := newDispatchEffectJournal(t)
	h.fail["resolve"] = errors.New("resolution unavailable")
	result := h.call(context.Background(), h.deps(), dispatchEffectArgs("redispatch"))
	if !result.IsError {
		t.Fatal("resolution failure returned ordinary success")
	}
	text := daemonResultText(t, result)
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("accepted result discarded: %s", text)
	}
	if fields["status"] != "occurrence_needs_operator_recovery" || fields["submission_outcome"] != "accepted" || fields["run_id"] == "" || fields["admission_key"] == "" || !strings.Contains(text, "resolution unavailable") {
		t.Fatalf("accepted identity/cause missing: %s", text)
	}
	if len(h.endIDs) != 0 {
		t.Fatalf("accepted session ended: %v", h.endIDs)
	}
}
func TestHandleRedispatchUnknownShowsRetryIdentity(t *testing.T) {
	h := newDispatchEffectJournal(t)
	h.fail["submit"] = context.DeadlineExceeded
	result := h.call(context.Background(), h.deps(), dispatchEffectArgs("redispatch"))
	text := daemonResultText(t, result)
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("unknown result discarded: %s", text)
	}
	if !result.IsError || fields["status"] != "submission_unknown" || fields["run_id"] == "" || fields["admission_key"] == "" {
		t.Fatalf("unknown retry identity missing: %s", text)
	}
}

func TestHandleRedispatchAdmissionConflictHoldsSession(t *testing.T) {
	h := newDispatchEffectJournal(t)
	deps := h.deps()
	if _, err := h.bind(h.SubmitTask); err != nil {
		t.Fatal(err)
	}
	queue := mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		switch method {
		case hostproto.MethodRunContract:
			return json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: h.provider.Namespace})
		case hostproto.MethodEnqueue:
			h.effects = append(h.effects, "submit")
			return nil, &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "admission key already holds a different digest"}
		default:
			return h.provider.Invoke(ctx, method, raw)
		}
	}, nil)
	deps.Enqueuer = queue
	deps.LocalEnqueuer = queue
	result := h.call(context.Background(), deps, dispatchEffectArgs("redispatch"))
	text := daemonResultText(t, result)
	var fields map[string]any
	if err := json.Unmarshal([]byte(text), &fields); err != nil {
		t.Fatalf("unknown result discarded: %s", text)
	}
	runID, _ := fields["run_id"].(string)
	admissionKey, _ := fields["admission_key"].(string)
	if !result.IsError || fields["status"] != "submission_unknown" || fields["submission_outcome"] != "unknown" || runID == "" || admissionKey == "" {
		t.Errorf("conflict retry identity missing: %s", text)
	}
	for _, effect := range h.effects {
		if effect == "restore" {
			t.Error("conflict compensated potentially accepted work")
		}
	}
	if len(h.endIDs) != 0 {
		t.Errorf("uncertain session abandoned: %v", h.endIDs)
	}
}

func TestHandleAdmissionReplayRefusalPreservesIdentity(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		t.Run(action, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			h.lostKind, h.lostCause = "acceptance", context.DeadlineExceeded
			args := dispatchEffectArgs(action)
			args["admission_key"] = "recorded-key"
			first := h.call(t.Context(), h.deps(), args)
			var before map[string]any
			if err := json.Unmarshal([]byte(daemonResultText(t, first)), &before); err != nil {
				t.Fatal(err)
			}
			// Exact reconciliation state machine: a lost reply follows one committed acceptance and retains unknown host disposition.
			if !first.IsError || before["submission_outcome"] != "unknown" || h.enqueues != 1 {
				t.Fatalf("lost receipt reply=%v calls=%d", before, h.enqueues)
			}
			beforeReads := h.reads
			h.fail["submit"] = nil
			h.effects = nil
			replay := h.call(t.Context(), h.deps(), args)
			var after map[string]any
			if err := json.Unmarshal([]byte(daemonResultText(t, replay)), &after); err != nil {
				t.Fatal(err)
			}
			// Exact reconciliation state machine: retained acceptance settles read-only with the frozen occurrence identity.
			if replay.IsError || after["submission_outcome"] != "accepted" || after["admission_key"] != before["admission_key"] || after["run_id"] != before["run_id"] || after["session_id"] != before["session_id"] || h.enqueues != 1 || h.guardedCalls.Load() != 1 || h.reads <= beforeReads {
				t.Fatalf("refusal lost identity: %s guarded_calls=%d", daemonResultText(t, replay), h.guardedCalls.Load())
			}
			for _, effect := range h.effects {
				if effect == "submit" || effect == "end" || effect == "restore" || effect == "reopen" || effect == "begin" || effect == "models" {
					t.Fatalf("replay effect: %v", h.effects)
				}
			}
		})
	}
}
