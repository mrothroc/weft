package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strings"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// RememberSchedulerCancellation records the exact command before delivery. The
// command digest binds its private target handle; only public origin facts are
// stored in the effect's inspection-visible command body. The stable cancel
// owner is the admission row (scope, key, run) plus that origin; handle-bound
// commands continue beneath it and leave immutable prior command intents.
func (s *Store) RememberSchedulerCancellation(ctx context.Context, r Record, p daemonproto.SchedulerDispatchCancelParams) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = daemonproto.DecodeSchedulerDispatchCancelParams(raw); err != nil {
		return err
	}
	if p.Target == nil || r.Kind != "scheduler" {
		return ErrConflict
	}
	return s.immediate(ctx, func(c *sql.Conn) error {
		v, err := s.checkProviderEpoch(ctx, c, r, *p.Target)
		if err != nil {
			return err
		}
		body, err := json.Marshal(p.Origin)
		if err != nil {
			return err
		}
		if old, ok := v.Effects["scheduler_cancel"]; ok {
			if old.Origin != "scheduler_cancel_v1" || string(old.Command) != string(body) || old.Generation != r.ObservedRecoveryGeneration {
				return ErrConflict
			}
			if old.ID == p.EffectID {
				if old.Digest != p.CommandDigest {
					return ErrConflict
				}
				return nil
			}
			// The row and checkProviderEpoch bind the current handle to this exact
			// occurrence/run. A new command may continue it, never replace that run.
			key := "scheduler_cancel:" + old.ID
			if prior, exists := v.Effects[key]; exists && !reflect.DeepEqual(prior, old) {
				return ErrConflict
			}
			v.Effects[key] = old
		}
		v.Effects["scheduler_cancel"] = Effect{ID: p.EffectID, Digest: p.CommandDigest, State: "intent", Origin: "scheduler_cancel_v1", Generation: r.ObservedRecoveryGeneration, Command: body}
		return saveSubmission(ctx, c, r, v)
	})
}

// Provider cancellation produces the same seal/abandon receipts as ordinary
// compensation, atomically under its writer. Adopt those receipts only for a
// previously recorded exact cancel, never from an unsolicited snapshot.
func schedulerCancellationEffect(r Record, v *Submission, receipt daemonproto.DispatchLifecycleReceipt) (Effect, error) {
	cancel, ok := v.Effects["scheduler_cancel"]
	if id, valid := strings.CutSuffix(receipt.EffectID, ":"+receipt.Kind); valid && (!ok || cancel.ID != id) {
		cancel, ok = v.Effects["scheduler_cancel:"+id]
	}
	if !ok || r.Kind != "scheduler" || cancel.Origin != "scheduler_cancel_v1" || cancel.Generation != r.ObservedRecoveryGeneration || receipt.EffectID != cancel.ID+":"+receipt.Kind {
		return Effect{}, ErrConflict
	}
	if receipt.Kind != "seal_rejected" && receipt.Kind != "abandon" {
		return Effect{}, ErrConflict
	}
	command := daemonproto.DispatchLifecycleCommand{Kind: receipt.Kind}
	digest, err := daemonproto.DispatchLifecycleCommandDigest(receipt.Binding, command)
	if err != nil || digest != receipt.CommandDigest || v.Provider.AcceptedReceipt != nil {
		return Effect{}, ErrConflict
	}
	if receipt.Kind == "seal_rejected" {
		v.Sealed = true
		v.Outcome = "rejected"
	} else if !v.Sealed || v.Effects["seal_rejected"].State != "ack" || v.Effects["reopen"].State == "intent" || v.Effects["reopen"].State == "ack" {
		return Effect{}, ErrConflict
	}
	raw, err := json.Marshal(command)
	if err != nil {
		return Effect{}, err
	}
	return Effect{ID: receipt.EffectID, Digest: digest, State: "intent", Origin: providerReceiptOrigin, Generation: r.ObservedRecoveryGeneration, Command: raw}, nil
}
