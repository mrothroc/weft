package sqlite_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func policyAcceptance(t *testing.T, f *nativeSettlementFixture) conformancetest.Acceptance {
	t.Helper()
	view, err := f.native.Context(t.Context(), daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: f.namespace, RepoRoot: f.root, EntityRef: f.task, DecisionID: f.decision})
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "policy-preparation", ExpectedProviderNamespace: f.namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: f.task, RepoRoot: f.root, AgentID: "conformance", ExecutionSource: "redispatch", Metadata: map[string]string{"escalation_id": f.decision, "escalation_revision": view.Decisions[0].Revision, "settlement_contract": daemonproto.DispatchSettlementContract, daemonproto.OutsideDecisionContextRevision: view.ContextRevision}}}
	grant, err := f.life.Reserve(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	binding := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: f.root, AdmissionKey: "policy-operation", ProviderAdmissionKey: "policy-provider", RunID: "policy-run", InputDigest: strings.Repeat("a", 64), TaskID: f.task, EscalationID: f.decision, SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: f.root}
	opened, err := f.life.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: binding, Generation: "1", ClaimID: "policy-claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: f.namespace})
	if err != nil {
		t.Fatal(err)
	}
	actor, reason := f.fixture().Actor, "retry"
	command := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Actor: &actor, Reason: &reason}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(binding, command)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.life.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: binding, Handle: opened.Handle, ExpectedProviderNamespace: f.namespace, EffectID: "policy-reopen", CommandDigest: digest, Command: command}); err != nil {
		t.Fatal(err)
	}
	raw, err := f.fixture().BuildAcceptanceRequest(t.Context(), binding)
	if err != nil {
		t.Fatal(err)
	}
	digest, err = daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return conformancetest.Acceptance{Binding: binding, Handle: opened.Handle, OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: f.namespace, EffectID: "policy-acceptance", Request: raw, RequestDigest: digest}
}
func changeProjectPolicy(t *testing.T, f *nativeSettlementFixture) {
	t.Helper()
	task, err := f.store.GetTask(t.Context(), f.task)
	if err != nil {
		t.Fatal(err)
	}
	workflow := "changed-workflow"
	if _, err = f.store.UpdateProject(t.Context(), task.ProjectID, model.UpdateProject{ProcessName: &workflow}); err != nil {
		t.Fatal(err)
	}
}
func TestNativeDecisionWorkflowChangeBeforeAcceptanceRefused(t *testing.T) {
	f := newNativeSettlementFixture(t)
	a := policyAcceptance(t, f)
	changeProjectPolicy(t, f)
	_, err := f.fixture().Accept(t.Context(), a)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.ErrorKind() != daemonproto.ErrorKindLifecycleConflict {
		t.Fatalf("workflow changed after Reserve but acceptance was not refused: %v", err)
	}
	count, err := f.fixture().AcceptedCount(t.Context())
	if err != nil || count != 0 {
		t.Fatalf("refused acceptance left effects: %d/%v", count, err)
	}
}
func TestNativeDecisionPolicyReplayPreservesFrozenOccurrence(t *testing.T) {
	f := newNativeSettlementFixture(t)
	a := policyAcceptance(t, f)
	frozen := bytes.Clone(a.Request)
	original, err := f.fixture().Accept(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	var before, originalReservation []byte
	if err = f.store.DB().QueryRow("SELECT binding FROM decision_consumption_claims WHERE preparation_id=?", a.Binding.PreparationID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err = f.store.DB().QueryRow("SELECT request FROM dispatch_session_reservations WHERE preparation_id=?", a.Binding.PreparationID).Scan(&originalReservation); err != nil {
		t.Fatal(err)
	}
	changeProjectPolicy(t, f)
	if err = f.reopen(); err != nil {
		t.Fatal(err)
	}
	replay, err := f.fixture().Accept(t.Context(), a)
	if err != nil || !reflect.DeepEqual(original, replay) || !bytes.Equal(frozen, a.Request) {
		t.Fatalf("historical replay changed frozen occurrence: %v", err)
	}
	var after, replayReservation []byte
	if err = f.store.DB().QueryRow("SELECT binding FROM decision_consumption_claims WHERE preparation_id=?", a.Binding.PreparationID).Scan(&after); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("frozen binding changed: %v", err)
	}
	if err = f.store.DB().QueryRow("SELECT request FROM dispatch_session_reservations WHERE preparation_id=?", a.Binding.PreparationID).Scan(&replayReservation); err != nil || !bytes.Equal(originalReservation, replayReservation) {
		t.Fatalf("frozen reservation bytes changed: %v", err)
	}
	raw, err := json.Marshal(replay)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReceipt(raw); err != nil {
		t.Fatal(err)
	}
}
