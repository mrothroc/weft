package receiptprovider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

func receiptFixture(t *testing.T, hooks Hooks) (*Provider, hostproto.EnqueueParams) {
	t.Helper()
	p := New(hooks)
	grant, err := p.Reserve(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "preparation", ExpectedProviderNamespace: p.Namespace, Begin: daemonproto.DispatchSessionBegin{TaskID: "subject", RepoRoot: t.TempDir(), AgentID: "fixture", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	b := daemonproto.DispatchLifecycleBinding{AuthorityID: "authority", Scope: "scope", AdmissionKey: "operation", ProviderAdmissionKey: "provider-key", RunID: "run", InputDigest: strings.Repeat("a", 64), TaskID: "subject", EscalationID: "escalation", SessionID: grant.SessionID, PreparationID: grant.PreparationID, RepoRoot: p.beginRoot(grant.PreparationID)}
	opened, err := p.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: b, Generation: "1", ClaimID: "claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: p.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	run := executor.RunAdmission{RunID: b.RunID, Placement: "pool", DispatchedAt: time.Now().UTC()}
	request, err := json.Marshal(map[string]any{"task_id": b.TaskID, "admission_key": b.ProviderAdmissionKey, "run_admission": run, "task_spec": []byte(`{}`), "required_engine": "fixture", "labels": map[string]string{"project_root": b.RepoRoot}, "contract": map[string]string{"execution_timeout": "30m"}})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := daemonproto.DispatchRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	return p, hostproto.EnqueueParams{RunContractVersion: 1, Request: request, AvailableExecutors: []string{"fixture"}, ExpectedDedupNamespaceID: p.Namespace, LifecycleBinding: &b, LifecycleHandle: &opened.Handle, AcceptanceEffectID: "acceptance", RequestDigest: digest, SessionOwnershipToken: grant.OwnershipToken}
}

func TestReceiptProviderAcceptanceSurvivesLostReply(t *testing.T) {
	var effects atomic.Int32
	lost := errors.New("lost reply")
	p, request := receiptFixture(t, Hooks{Submit: func(context.Context, hostproto.EnqueueParams) error { effects.Add(1); return nil }, After: func(_ context.Context, method string) error {
		if method == hostproto.MethodEnqueue {
			return lost
		}
		return nil
	}})
	if _, err := p.SubmitGuarded(t.Context(), request); !errors.Is(err, lost) {
		t.Fatalf("lost reply=%v", err)
	}
	p.Hooks.After = nil
	read, err := p.Read(t.Context(), daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: *request.LifecycleBinding, Handle: *request.LifecycleHandle, ExpectedProviderNamespace: p.Namespace})
	if err != nil || read.Phase != "accepted" || len(read.Receipts) != 1 {
		t.Fatalf("retained acceptance=%+v err=%v", read, err)
	}
	raw, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReadResult(raw); err != nil {
		t.Fatal(err)
	}
	result, err := p.SubmitGuarded(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = hostproto.DecodeGuardedEnqueueResult(raw, request); err != nil {
		t.Fatal(err)
	}
	if effects.Load() != 1 {
		t.Fatal("replay repeated acceptance effect")
	}
}

func TestReceiptProviderRejectsStaleHandleBeforeDuplicate(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	if _, err := p.SubmitGuarded(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: *request.LifecycleBinding, Generation: "2", ClaimID: "successor", OwnershipToken: request.SessionOwnershipToken, ExpectedProviderNamespace: p.Namespace}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SubmitGuarded(t.Context(), request); err == nil {
		t.Fatal("stale duplicate accepted")
	}
}

func TestReceiptProviderExclusiveReservationAndConditionalRelease(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	original := p.reservations[request.LifecycleBinding.PreparationID].params
	competing := original
	competing.PreparationID = "competing"
	if _, err := p.Reserve(t.Context(), competing); err == nil {
		t.Fatal("competing reservation shared ownership")
	}
	release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: original.PreparationID, SessionID: request.LifecycleBinding.SessionID, OwnershipToken: "foreign", ExpectedProviderNamespace: p.Namespace}
	if _, err := p.Release(t.Context(), release); err == nil {
		t.Fatal("foreign token released ownership")
	}
	release.OwnershipToken = request.SessionOwnershipToken
	if _, err := p.Release(t.Context(), release); err == nil {
		t.Fatal("bound reservation was preliminarily released")
	}
}

func TestReceiptProviderRejectsCrossKindEffectIdentity(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	reason, actor := "retry", hostproto.RedispatchClaimant
	command := daemonproto.DispatchLifecycleCommand{Kind: "reopen", Reason: &reason, Actor: &actor}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(*request.LifecycleBinding, command)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := p.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: *request.LifecycleBinding, Handle: *request.LifecycleHandle, EffectID: request.AcceptanceEffectID, CommandDigest: digest, Command: command, ExpectedProviderNamespace: p.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(applied)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleApplyResult(raw); err != nil {
		t.Fatal(err)
	}
	if _, err = p.SubmitGuarded(t.Context(), request); err == nil {
		t.Fatal("acceptance reused a reopen effect identity")
	}
}

func TestReceiptProviderRepliesDoNotMutateRetainedAuthority(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	first, err := p.SubmitGuarded(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	first.LifecycleReceipt.RunAdmission.RunID = "caller-mutation"
	replay, err := p.SubmitGuarded(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if replay.RunAdmission.RunID != request.LifecycleBinding.RunID {
		t.Fatal("caller modified retained acceptance authority")
	}
}

func TestReceiptProviderProtocolIngress(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	raw, err := json.Marshal(daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: *request.LifecycleBinding, Handle: *request.LifecycleHandle, ExpectedProviderNamespace: p.Namespace})
	if err != nil {
		t.Fatal(err)
	}
	response, err := p.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleRead, raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReadResult(response); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Invoke(t.Context(), daemonproto.MethodDispatchLifecycleContract, json.RawMessage(`{"version":1,"version":1}`)); err == nil {
		t.Fatal("duplicate protocol field accepted")
	}
	if _, err = p.Invoke(t.Context(), "retired-mutation", json.RawMessage(`{}`)); err == nil {
		t.Fatal("retired method accepted")
	}
}

func TestReceiptProviderAdvancesRejectedCandidateWithoutRevival(t *testing.T) {
	p, request := receiptFixture(t, Hooks{})
	for _, kind := range []string{"seal_rejected", "abandon"} {
		command := daemonproto.DispatchLifecycleCommand{Kind: kind}
		digest, err := daemonproto.DispatchLifecycleCommandDigest(*request.LifecycleBinding, command)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Apply(t.Context(), daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: *request.LifecycleBinding, Handle: *request.LifecycleHandle, EffectID: kind, CommandDigest: digest, Command: command, ExpectedProviderNamespace: p.Namespace}); err != nil {
			t.Fatal(err)
		}
	}
	reserve := p.reservations[request.LifecycleBinding.PreparationID].params
	reserve.PreparationID = "successor-preparation"
	grant, err := p.Reserve(t.Context(), reserve)
	if err != nil {
		t.Fatal(err)
	}
	next := *request.LifecycleBinding
	next.RunID = "successor-run"
	next.ProviderAdmissionKey = "successor-key"
	next.SessionID = grant.SessionID
	next.PreparationID = grant.PreparationID
	if _, err = p.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: next, Generation: "2", ClaimID: "successor-claim", OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: p.Namespace}); err != nil {
		t.Fatalf("fully rejected candidate did not advance: %v", err)
	}
	prior := p.history[candidateKey(*request.LifecycleBinding)]
	if prior == nil || len(prior.receipts) != 2 {
		t.Fatal("candidate advance discarded terminal receipt history")
	}
	if _, err = p.Open(t.Context(), daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: *request.LifecycleBinding, Generation: "3", ClaimID: "revival", OwnershipToken: request.SessionOwnershipToken, ExpectedProviderNamespace: p.Namespace}); err == nil {
		t.Fatal("historical rejected candidate revived")
	}
}
