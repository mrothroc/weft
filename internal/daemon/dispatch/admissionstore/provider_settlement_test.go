package admissionstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

func settlementJournalFixture(t *testing.T) (*Store, Record, daemonproto.DispatchLifecycleReadParams, daemonproto.DispatchLifecycleReceipt) {
	t.Helper()
	s, r, _, _, epoch := acceptedResolutionFixture(t)
	if err := s.immediate(t.Context(), func(c *sql.Conn) error {
		v, err := loadSubmission(t.Context(), c, r)
		if err != nil {
			return err
		}
		v.Outcome = ""
		v.Provider.Settlement = &SettlementControl{Version: 1, Mode: ProviderSettlementOrigin, Namespace: epoch.ExpectedProviderNamespace, Revision: "pending-r1"}
		return saveSubmission(t.Context(), c, r, v)
	}); err != nil {
		t.Fatal(err)
	}
	actor, reason := "actor", "retry"
	reopen, err := s.GrantProviderEffect(t.Context(), r, epoch, daemonproto.DispatchLifecycleCommand{Kind: "reopen", Actor: &actor, Reason: &reason})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "open", effectReceipt(reopen))); err != nil {
		t.Fatal(err)
	}
	_, request, err := s.BeginGuardedSubmission(t.Context(), r, epoch, DedupContract, epoch.ExpectedProviderNamespace, time.Now(), guardedJournalBuild(t, r, epoch))
	if err != nil {
		t.Fatal(err)
	}
	a := acceptanceReceipt(t, request)
	if _, err = s.SettleProviderSnapshot(t.Context(), r, epoch, snapshotBytes(t, epoch, "accepted", a)); err != nil {
		t.Fatal(err)
	}
	return s, r, epoch, a
}

func TestProviderSettlementMissingControlPreservesRefusal(t *testing.T) {
	s, r, _, _, _ := acceptedResolutionFixture(t)
	ack, err := s.ProviderResolutionAcknowledged(t.Context(), r, "answer", "actor")
	if !errors.Is(err, dispatcherrors.ErrAtomicResolutionUnavailable) || ack {
		t.Fatalf("missing settlement control lost typed refusal: ack=%t err=%v", ack, err)
	}
}

func TestProviderSettlementReceiptRestartAndFence(t *testing.T) {
	s, r, epoch, a := settlementJournalFixture(t)
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: "pending-r1", Answer: "answer", Actor: "actor", AcceptanceEffectID: a.EffectID, AcceptanceCommandDigest: a.CommandDigest}
	p, err := s.GrantProviderResolution(t.Context(), r, epoch, command)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	receipt := daemonproto.DispatchSettlementReceipt{Version: 1, Binding: epoch.Binding, EffectID: p.EffectID, Kind: "resolve", CommandDigest: p.CommandDigest, AppliedGeneration: epoch.Handle.Generation, Result: "applied", AcknowledgedAt: now, Command: command, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: epoch.Binding.EscalationID, TaskID: epoch.Binding.TaskID, PreviousRevision: "pending-r1", Revision: "resolved-r2", Answer: "answer", ResolvedBy: "actor", ResolvedAt: now}}
	old := epoch
	oldSnapshot := daemonproto.DispatchSettlementReadResult{Version: 1, Lifecycle: daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, ProviderNamespace: epoch.ExpectedProviderNamespace, Phase: "accepted", Receipts: []daemonproto.DispatchLifecycleReceipt{a}}, Receipts: []daemonproto.DispatchSettlementReceipt{receipt}}
	oldRaw, err := json.Marshal(oldSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	epoch = receiptEpoch(t, New(s.path), r)
	snapshot := daemonproto.DispatchSettlementReadResult{Version: 1, Lifecycle: daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, ProviderNamespace: epoch.ExpectedProviderNamespace, Phase: "accepted", Receipts: []daemonproto.DispatchLifecycleReceipt{a}}, Receipts: []daemonproto.DispatchSettlementReceipt{receipt}}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleSettlementSnapshot(t.Context(), r, old, oldRaw); err == nil {
		t.Fatal("stale epoch acknowledged resolution")
	}
	if _, err = New(s.path).SettleSettlementSnapshot(t.Context(), r, epoch, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleSettlementSnapshot(t.Context(), r, epoch, raw); err != nil {
		t.Fatal(err)
	}
	ack, err := s.ProviderResolutionAcknowledged(t.Context(), r, "answer", "actor")
	if err != nil || !ack {
		t.Fatal("receipt was not acknowledged", err)
	}
	if _, _, err = s.GrantAtomicResolution(t.Context(), r, epoch, epoch.Binding.EscalationID, "answer", "actor"); !errors.Is(err, ErrRecovery) {
		t.Fatal("remote intent became local", err)
	}
}

func TestProviderSettlementRejectsSyntheticRecovery(t *testing.T) {
	s, r, epoch, a := settlementJournalFixture(t)
	p, err := s.GrantProviderResolution(t.Context(), r, epoch, daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: "pending-r1", Answer: "answer", Actor: "actor", AcceptanceEffectID: a.EffectID, AcceptanceCommandDigest: a.CommandDigest})
	if err != nil {
		t.Fatal(err)
	}
	sel := RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	v, err := s.InspectRecovery(t.Context(), sel, "operator")
	if err != nil {
		t.Fatal(err)
	}
	v, err = s.BeginRecovery(t.Context(), sel, "operator", v.Plan)
	if err != nil {
		t.Fatal(err)
	}
	evidence := RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, ProviderNamespace: v.Submission.Namespace, Reason: "retry receipt", Reference: "investigation", ClientsStopped: true, RequestsDrained: true, Effects: map[string]RecoveryFact{"resolve": {ID: p.EffectID, Digest: p.CommandDigest, Result: "not_applied"}}}
	if _, err = s.CompleteRecovery(t.Context(), sel, "operator", evidence); err == nil {
		t.Fatal("operator deleted receipt-managed intent")
	}
	evidence.Version = 2
	fact := evidence.Effects["resolve"]
	fact.Result = "resume_receipt_reconciliation"
	evidence.Effects["resolve"] = fact
	v, err = s.CompleteRecovery(t.Context(), sel, "operator", evidence)
	if err != nil {
		t.Fatal(err)
	}
	if v.Submission.RecoveryID != "" || v.Submission.Effects["resolve"].ID != p.EffectID || v.Submission.Effects["resolve"].State != "intent" {
		t.Fatal("resume changed effect identity")
	}
}
