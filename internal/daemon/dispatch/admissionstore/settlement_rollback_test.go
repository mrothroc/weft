package admissionstore

import (
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestProviderSettlementAcknowledgementRollsBackEvidence(t *testing.T) {
	s, r, epoch, a := settlementJournalFixture(t)
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: "pending-r1", Answer: "answer", Actor: "actor", AcceptanceEffectID: a.EffectID, AcceptanceCommandDigest: a.CommandDigest}
	p, err := s.GrantProviderResolution(t.Context(), r, epoch, command)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	receipt := daemonproto.DispatchSettlementReceipt{Version: 1, Binding: epoch.Binding, EffectID: p.EffectID, Kind: "resolve", CommandDigest: p.CommandDigest, AppliedGeneration: epoch.Handle.Generation, Result: "applied", AcknowledgedAt: now, Command: command, Resolution: daemonproto.DispatchSettlementResolution{EscalationID: epoch.Binding.EscalationID, TaskID: epoch.Binding.TaskID, PreviousRevision: command.EscalationRevision, Revision: "resolved-r2", Answer: command.Answer, ResolvedBy: command.Actor, ResolvedAt: now}}
	raw, err := json.Marshal(daemonproto.DispatchSettlementReadResult{Version: 1, Lifecycle: daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, ProviderNamespace: epoch.ExpectedProviderNamespace, Phase: "accepted", Receipts: []daemonproto.DispatchLifecycleReceipt{a}}, Receipts: []daemonproto.DispatchSettlementReceipt{receipt}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, err := c.ExecContext(t.Context(), `CREATE TRIGGER reject_remote_ack BEFORE UPDATE ON dispatch_enqueue_submissions BEGIN SELECT RAISE(ABORT,'injected ack failure'); END;`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleSettlementSnapshot(t.Context(), r, epoch, raw); err == nil {
		t.Fatal("injected journal failure succeeded")
	}
	view, err := New(s.path).InspectRecovery(t.Context(), RecoverySelector{Key: r.Key, RunID: r.Run.RunID}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range view.ProviderEvidence {
		if e.Kind == "resolve" {
			t.Fatal("evidence escaped acknowledgement rollback")
		}
	}
	if view.Submission.Effects["resolve"].State != "intent" {
		t.Fatal("failed journal transaction acknowledged resolution")
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, err := c.ExecContext(t.Context(), "DROP TRIGGER reject_remote_ack")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleSettlementSnapshot(t.Context(), r, epoch, raw); err != nil {
		t.Fatal(err)
	}
}
