package daemonproto

import (
	"encoding/json"
	"testing"
)

func TestRetiredDispatchMutationWirePin(t *testing.T) {
	raw, err := json.Marshal(RetiredDispatchMutation())
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"code":"METHOD_NOT_SUPPORTED","message":"dispatch lifecycle receipts are required","details":{"error_kind":"provider_lifecycle_receipts_required","replacement_method":"dispatch_lifecycle_apply"}}`
	if string(raw) != want {
		t.Fatalf("retirement envelope changed: %s", raw)
	}
}

func TestDecodeRetiredDispatchParamsRequiresIdentifiers(t *testing.T) {
	for _, tc := range []struct{ name, method, raw, message string }{
		{"reopen-id", MethodTaskReopenForRedispatch, `{"claimant":"owner"}`, "task_reopen_for_redispatch requires task_id"},
		{"reopen-claimant", MethodTaskReopenForRedispatch, `{"task_id":"subject"}`, "task_reopen_for_redispatch requires claimant"},
		{"restore-id", MethodTaskRestoreEscalated, `{}`, "task_restore_escalated requires task_id"},
		{"unrelated", MethodEnqueue, `{}`, "unknown retired dispatch method"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pe := requireEnqueueProtocolError(t, DecodeRetiredDispatchParams(tc.method, json.RawMessage(tc.raw)), CodeInvalidParams, "")
			if pe.Message != tc.message {
				t.Fatalf("wrong refusal: %v", pe)
			}
		})
	}
}
