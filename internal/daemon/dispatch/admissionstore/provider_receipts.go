package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
)

const providerReceiptOrigin = "provider_receipt_v1"

func (s *Store) BeginGuardedSubmission(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, contract, namespace string, now time.Time, build func(executor.RunAdmission) ([]byte, error)) (Invocation, hostproto.EnqueueParams, error) {
	var envelope hostproto.EnqueueParams
	a, err := s.beginSubmission(ctx, r, contract, namespace, now, build, &epoch, &envelope)
	if err != nil {
		return Invocation{}, hostproto.EnqueueParams{}, err
	}
	return a, envelope, nil
}
func (s *Store) FinishGuardedSubmission(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, token, result string) (Submission, error) {
	return s.finishSubmission(ctx, r, token, result, &epoch, nil)
}

func (s *Store) GrantProviderEffect(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, command daemonproto.DispatchLifecycleCommand) (out daemonproto.DispatchLifecycleApplyParams, err error) {
	commandDigest, err := daemonproto.DispatchLifecycleCommandDigest(epoch.Binding, command)
	if err != nil {
		return out, err
	}
	encoded, err := json.Marshal(command)
	if err != nil {
		return out, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		if old, ok := v.Effects[command.Kind]; ok {
			if old.Digest != commandDigest || string(old.Command) != string(encoded) {
				return ErrConflict
			}
			if old.State == "intent" && (old.Origin != providerReceiptOrigin || old.Generation != r.ObservedRecoveryGeneration) {
				return ErrRecovery
			}
			if old.State != "intent" && old.State != "ack" && old.State != "not_applied" {
				return ErrConflict
			}
			out = daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, EffectID: old.ID, CommandDigest: old.Digest, Command: command, ExpectedProviderNamespace: epoch.ExpectedProviderNamespace}
			return nil
		}
		switch command.Kind {
		case "reopen":
			if r.Kind != "redispatch" || v.Sealed || v.Outcome != "" {
				return ErrConflict
			}
		case "seal_rejected":
			if !v.Sealed || v.Outcome != "rejected" {
				return ErrConflict
			}
		case "restore":
			if !v.Sealed || v.Outcome != "rejected" || v.Effects["seal_rejected"].State != "ack" || v.Effects["reopen"].State != "ack" {
				return ErrConflict
			}
		case "abandon":
			if !v.Sealed || v.Outcome != "rejected" || v.Effects["seal_rejected"].State != "ack" || v.Effects["reopen"].State == "intent" || v.Effects["reopen"].State == "ack" && v.Effects["restore"].State != "ack" {
				return ErrConflict
			}
		default:
			return ErrConflict
		}
		e := Effect{ID: uuid.NewString(), Digest: commandDigest, State: "intent", Origin: providerReceiptOrigin, Generation: r.ObservedRecoveryGeneration, Command: encoded}
		v.Effects[command.Kind] = e
		if err = saveSubmission(ctx, c, r, v); err != nil {
			return err
		}
		out = daemonproto.DispatchLifecycleApplyParams{Version: 1, Binding: epoch.Binding, Handle: epoch.Handle, EffectID: e.ID, CommandDigest: e.Digest, Command: command, ExpectedProviderNamespace: epoch.ExpectedProviderNamespace}
		return nil
	})
	if err != nil {
		return daemonproto.DispatchLifecycleApplyParams{}, err
	}
	return out, nil
}

func saveProviderEvidence(ctx context.Context, c journalTransaction, r Record, epoch daemonproto.DispatchLifecycleReadParams, id, kind, commandDigest string, raw []byte) error {
	var old []byte
	err := c.QueryRowContext(ctx, "SELECT evidence FROM dispatch_provider_evidence WHERE run_id=? AND effect_id=?", r.Run.RunID, id).Scan(&old)
	if err == nil {
		if string(old) != string(raw) {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO dispatch_provider_evidence(run_id,effect_id,kind,command_digest,evidence,host_generation,host_claim_id) VALUES(?,?,?,?,?,?,?)", r.Run.RunID, id, kind, commandDigest, raw, epoch.Handle.Generation, epoch.Handle.ClaimID)
	return err
}

func settleProviderReceipt(ctx context.Context, c journalTransaction, r Record, epoch daemonproto.DispatchLifecycleReadParams, v *Submission, receipt daemonproto.DispatchLifecycleReceipt) error {
	if receipt.Binding != v.Provider.Binding {
		return ErrConflict
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return ErrConflict
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReceipt(encoded); err != nil {
		return err
	}
	if receipt.Kind == "acceptance" {
		p := v.Provider
		if p.AcceptanceEffectID == "" || receipt.EffectID != p.AcceptanceEffectID || receipt.CommandDigest != p.AcceptanceDigest || receipt.RequestDigest != p.RequestDigest || v.Sealed {
			return ErrConflict
		}
		facts, err := hostproto.DecodeEnqueueAdmissionFacts(v.Request)
		if err != nil {
			return ErrConflict
		}
		if receipt.RunAdmission == nil || receipt.RunAdmission.RunID != facts.Run.RunID || receipt.RunAdmission.Placement != facts.Run.Placement || receipt.RunAdmission.PredecessorRunID != facts.Run.PredecessorRunID || !receipt.RunAdmission.DispatchedAt.Equal(facts.Run.DispatchedAt) {
			return ErrConflict
		}
		if err = saveProviderEvidence(ctx, c, r, epoch, receipt.EffectID, receipt.Kind, receipt.CommandDigest, encoded); err != nil {
			return err
		}
		copy := receipt
		p.AcceptedReceipt = &copy
		v.Outcome = "accepted"
		v.Sealed = false
		return nil
	}
	e, ok := v.Effects[receipt.Kind]
	if !ok {
		e, err = schedulerCancellationEffect(r, v, receipt)
		if err != nil {
			return err
		}
		v.Effects[receipt.Kind] = e
		ok = true
	}
	if !ok || e.ID != receipt.EffectID || e.Digest != receipt.CommandDigest || e.State == "not_applied" {
		return ErrConflict
	}
	if e.State == "intent" && (e.Origin != providerReceiptOrigin || e.Generation != r.ObservedRecoveryGeneration) {
		return ErrRecovery
	}
	if err = saveProviderEvidence(ctx, c, r, epoch, receipt.EffectID, receipt.Kind, receipt.CommandDigest, encoded); err != nil {
		return err
	}
	e.State = "ack"
	e.Origin = providerReceiptOrigin
	e.AcknowledgedAt = timefmt.Format(receipt.AcknowledgedAt)
	v.Effects[receipt.Kind] = e
	return nil
}

// SettleProviderSnapshot saves immutable evidence and its aggregate under the
// current host fence. Receipt absence never settles an unknown queue invocation.
func (s *Store) SettleProviderSnapshot(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams, raw json.RawMessage) (out Submission, err error) {
	decoded, err := daemonproto.DecodeDispatchLifecycleResponse(epoch, raw)
	if err != nil {
		return out, err
	}
	snapshot, ok := decoded.(daemonproto.DispatchLifecycleReadResult)
	if !ok {
		return out, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		// Receipt enumeration is not causal order. A provider-atomic cancellation
		// must settle its seal before adopting its corresponding abandon receipt.
		if _, cancelled := v.Effects["scheduler_cancel"]; cancelled {
			for i, receipt := range snapshot.Receipts {
				if receipt.Kind == "seal_rejected" {
					snapshot.Receipts[0], snapshot.Receipts[i] = snapshot.Receipts[i], snapshot.Receipts[0]
					break
				}
			}
		}
		for _, receipt := range snapshot.Receipts {
			if err = settleProviderReceipt(ctx, c, r, epoch, &v, receipt); err != nil {
				return err
			}
		}
		if snapshot.Phase == "accepted" && v.Provider.AcceptedReceipt == nil {
			return ErrConflict
		}
		if (snapshot.Phase == "rejecting" || snapshot.Phase == "rejected") && (!v.Sealed || v.Outcome != "rejected" || v.Effects["seal_rejected"].State != "ack") {
			return ErrConflict
		}
		if e := v.Effects["reopen"]; e.State == "intent" && (snapshot.Phase == "rejecting" || snapshot.Phase == "rejected") {
			negative, err := json.Marshal(struct {
				Version                        int
				Binding                        daemonproto.DispatchLifecycleBinding
				EffectID, Digest, State, Phase string
			}{1, epoch.Binding, e.ID, e.Digest, "not_applied", snapshot.Phase})
			if err != nil {
				return ErrConflict
			}
			if err = saveProviderEvidence(ctx, c, r, epoch, e.ID, "reopen", e.Digest, negative); err != nil {
				return err
			}
			e.State = "not_applied"
			e.Origin = "provider_absence"
			v.Effects["reopen"] = e
		}
		if err = aggregate(ctx, c, r, &v); err != nil {
			return err
		}
		if err = saveSubmission(ctx, c, r, v); err != nil {
			return err
		}
		out = v
		return nil
	})
	if err != nil {
		return Submission{}, err
	}
	return out, nil
}

func (s *Store) SealGuardedUnused(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams) (sealed bool, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, epoch)
		if err != nil {
			return err
		}
		sealed, err = sealUnexposedProvider(ctx, c, r, v)
		return err
	})
	return sealed, err
}

// VetoUnusedProvider seals only an entirely unexposed host occurrence. It grants
// no provider effect or acknowledgement, so it can precede the RPC effect lock:
// an in-flight preparer must observe the veto before acquiring a queue intent.
// Published identity and recovery generation still guard this transaction.
func (s *Store) VetoUnusedProvider(ctx context.Context, r Record) (sealed bool, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, _, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		sealed, err = sealUnexposedProvider(ctx, c, r, v)
		return err
	})
	return sealed, err
}
func sealUnexposedProvider(ctx context.Context, c *sql.Conn, r Record, v Submission) (bool, error) {
	var exposed int
	if err := c.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_enqueue_attempts WHERE run_id=?", r.Run.RunID).Scan(&exposed); err != nil {
		return false, err
	}
	if exposed != 0 || v.Outcome == "accepted" || v.Outcome == "unknown" {
		return false, nil
	}
	v.Sealed = true
	v.Outcome = "rejected"
	return true, saveSubmission(ctx, c, r, v)
}
