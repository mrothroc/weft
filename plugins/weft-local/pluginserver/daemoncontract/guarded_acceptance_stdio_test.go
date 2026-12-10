package daemoncontract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

func TestGuardedAcceptanceRealStdioRetainsAcceptedEvidence(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	params, req := prepareGuardedStdioAdmission(t, h.daemonStdioSession, mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskSpec: []byte(`{"prompt":"guarded"}`), RequiredEngine: "codex", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}})
	first := servertest.MustResultBytes(t, h.Call(hostproto.MethodEnqueue, params))
	if _, err := hostproto.DecodeGuardedEnqueueResult(first, params); err != nil {
		t.Fatal(err)
	}
	if _, err := h.taskSvc.TransitionTaskAndClearClaim(t.Context(), req.TaskID, service.TaskClearClaimCommand{Status: model.TaskStatusCancelled, Force: true, Reason: "after acceptance"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.DB().Exec(`DELETE FROM task_queue`); err != nil {
		t.Fatal(err)
	}
	params.AvailableExecutors = []string{}
	replay := servertest.MustResultBytes(t, h.Call(hostproto.MethodEnqueue, params))
	if string(first) != string(replay) {
		t.Fatal("retired queue/task changed historical acceptance")
	}
}
func TestGuardedAcceptanceRealStdioPolicyRefusalIsClosed(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	params, req := prepareGuardedStdioAdmission(t, h.daemonStdioSession, mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskSpec: []byte(`{"prompt":"guarded"}`), RequiredEngine: "codex", Contract: daemonproto.EnqueueContract{ExecutionTimeout: "30m"}})
	if _, err := h.taskSvc.TransitionTaskAndClearClaim(t.Context(), req.TaskID, service.TaskClearClaimCommand{Status: model.TaskStatusCancelled, Force: true, Reason: "before acceptance"}); err != nil {
		t.Fatal(err)
	}
	response := h.Call(hostproto.MethodEnqueue, params)
	if response.Error == nil || response.Error.ErrorKind() != daemonproto.ErrorKindAdmissionPolicyRefused || response.Error.Details["reason"] != "task_state_unavailable" {
		t.Fatalf("missing authoritative refusal: %v", response.Error)
	}
	encoded, err := json.Marshal(response.Error.Details)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), params.SessionOwnershipToken) || strings.Contains(string(encoded), params.LifecycleHandle.Token) {
		t.Fatal("policy refusal exposed a bearer")
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 7 {
		t.Fatal("policy refusal details are not closed")
	}
	// Producer details alone do not provide receiver-side original-wire evidence.
	if _, err = daemonproto.DecodeDispatchAdmissionPolicyRefusal(response.Error, daemonproto.DispatchAdmissionPolicyRefusal{Binding: *params.LifecycleBinding, Generation: params.LifecycleHandle.Generation, ClaimID: params.LifecycleHandle.ClaimID, AcceptanceEffectID: params.AcceptanceEffectID, RequestDigest: params.RequestDigest}); err == nil {
		t.Fatal("map-only harness error minted receiver proof")
	}
}
