package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
)

const ProviderSettlementOrigin = "provider_settlement_v1"

type SettlementControl struct {
	Version                   int
	Mode, Namespace, Revision string
}

func settlementControl(v Submission) error {
	if v.Provider == nil || v.Provider.Settlement == nil {
		return dispatcherrors.ErrAtomicResolutionUnavailable
	}
	s := v.Provider.Settlement
	if s.Version != 1 || s.Mode != ProviderSettlementOrigin || s.Namespace != v.Provider.Namespace || !daemonproto.ValidLifecycleID(s.Revision) {
		return ErrRecovery
	}
	if v.Outcome != "accepted" || v.Sealed || v.Provider.AcceptedReceipt == nil {
		return ErrConflict
	}
	return nil
}

func settlementCommand(v Submission, c daemonproto.DispatchSettlementCommand) error {
	if err := settlementControl(v); err != nil {
		return err
	}
	a := v.Provider.AcceptedReceipt
	if c.EscalationRevision != v.Provider.Settlement.Revision || c.AcceptanceEffectID != a.EffectID || c.AcceptanceCommandDigest != a.CommandDigest {
		return ErrConflict
	}
	return nil
}

// GrantProviderResolution retains identity before Send. It cannot reinterpret a
// local, legacy or operator intent as remote provider evidence.
func (s *Store) GrantProviderResolution(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, command daemonproto.DispatchSettlementCommand) (out daemonproto.DispatchSettlementApplyParams, err error) {
	d, err := daemonproto.DispatchSettlementCommandDigest(epoch.Binding, command)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return out, err
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		if r.Kind != "redispatch" {
			return ErrConflict
		}
		if err = settlementCommand(v, command); err != nil {
			return err
		}
		e, exists := v.Effects["resolve"]
		if exists {
			if e.Origin != ProviderSettlementOrigin || e.Generation != r.ObservedRecoveryGeneration {
				return ErrRecovery
			}
			if e.Digest != d || string(e.Command) != string(raw) || (e.State != "intent" && e.State != "ack") {
				return ErrConflict
			}
		} else {
			e = Effect{ID: uuid.NewString(), Digest: d, Command: raw, State: "intent", Origin: ProviderSettlementOrigin, Generation: r.ObservedRecoveryGeneration}
			v.Effects["resolve"] = e
			if err = saveSubmission(ctx, c, r, v); err != nil {
				return err
			}
		}
		out = daemonproto.DispatchSettlementApplyParams{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, ExpectedProviderNamespace: epoch.ExpectedProviderNamespace, EffectID: e.ID, CommandDigest: e.Digest, Command: command}
		return nil
	})
	return out, err
}

func matchesSettlement(v Submission, receipt daemonproto.DispatchSettlementReceipt) error {
	if err := settlementCommand(v, receipt.Command); err != nil {
		return err
	}
	e := v.Effects["resolve"]
	command, err := json.Marshal(receipt.Command)
	if err != nil {
		return err
	}
	if e.Origin != ProviderSettlementOrigin || e.ID != receipt.EffectID || e.Digest != receipt.CommandDigest || string(e.Command) != string(command) || receipt.Binding != v.Provider.Binding || (e.State != "intent" && e.State != "ack") {
		return ErrConflict
	}
	return nil
}

// SettleSettlementSnapshot projects provider truth. Evidence and acknowledgement
// commit in one journal transaction; no escalation mutation happens here.
func (s *Store) SettleSettlementSnapshot(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, raw json.RawMessage) (out Submission, err error) {
	decoded, err := daemonproto.DecodeDispatchSettlementResponse(epoch, raw)
	if err != nil {
		return out, err
	}
	snapshot, ok := decoded.(daemonproto.DispatchSettlementReadResult)
	if !ok {
		return out, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		if err = settlementControl(v); err != nil {
			return err
		}
		for _, a := range snapshot.Lifecycle.Receipts {
			if err = settleProviderReceipt(ctx, c, r, epoch, &v, a); err != nil {
				return err
			}
		}
		if snapshot.Lifecycle.Phase != "accepted" {
			return ErrConflict
		}
		for _, receipt := range snapshot.Receipts {
			if err = matchesSettlement(v, receipt); err != nil {
				return err
			}
			e := v.Effects["resolve"]
			if e.Generation != r.ObservedRecoveryGeneration {
				return ErrRecovery
			}
			encoded, err := json.Marshal(receipt)
			if err != nil {
				return err
			}
			if err = saveProviderEvidence(ctx, c, r, epoch, e.ID, "resolve", e.Digest, encoded); err != nil {
				return err
			}
			e.State = "ack"
			e.AcknowledgedAt = timefmt.Format(receipt.AcknowledgedAt)
			v.Effects["resolve"] = e
		}
		if err = saveSubmission(ctx, c, r, v); err != nil {
			return err
		}
		out = v
		return nil
	})
	return out, err
}

// ProviderResolutionAcknowledged verifies retained immutable evidence before the
// read-only accepted replay shortcut, including the frozen attribution.
func (s *Store) ProviderResolutionAcknowledged(ctx context.Context, r Record, answer, actor string) (ack bool, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, _, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		if err = settlementControl(v); err != nil {
			return err
		}
		e := v.Effects["resolve"]
		if e.State != "ack" {
			return nil
		}
		var raw []byte
		if err = c.QueryRowContext(ctx, "SELECT evidence FROM dispatch_provider_evidence WHERE run_id=? AND effect_id=?", r.Run.RunID, e.ID).Scan(&raw); err != nil {
			return err
		}
		receipt, err := daemonproto.DecodeDispatchSettlementReceipt(raw)
		if err != nil {
			return err
		}
		if err = matchesSettlement(v, receipt); err != nil {
			return err
		}
		if receipt.Command.Answer != answer || receipt.Command.Actor != actor || e.Generation > r.ObservedRecoveryGeneration {
			return ErrConflict
		}
		ack = true
		return nil
	})
	return ack, err
}
