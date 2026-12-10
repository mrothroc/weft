// Archived v1 constructors support historical characterization tests only.
// Production admits new effects exclusively through signed-reference slots.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type AdhocArtifactReceipt struct {
	Ack    *executor.ArtifactAck
	Reason string
}

func PutAdhocTaskReceipt(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams, phase, refusal string, artifact ...AdhocArtifactReceipt) (daemonproto.TaskAdhocReceipt, error) {
	i := p.Intent
	a := i.Authority
	r := daemonproto.TaskAdhocReceipt{Version: 1, OperationID: p.Operation.ID, BindingID: i.BindingID, ReservationID: i.ReservationID, TaskRef: a.TaskRef, ActorID: i.ActorID, StoreID: i.StoreID, Run: a.Run, Kind: p.Operation.Kind, Digest: p.Operation.Digest, Phase: phase, Refusal: refusal}
	if len(artifact) > 0 {
		r.ArtifactReason = artifact[0].Reason
		if phase != "refused" {
			r.Artifact = artifact[0].Ack
		}
	}

	if p.Operation.Kind == "escalate" && phase == "closing" {
		command, err := daemonproto.DecodeTaskAdhocCommand(i.Command)
		if err != nil {
			return r, err
		}
		r.Event = command.Event
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	q, err := completionSQL(store)
	if err != nil {
		return r, err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO adhoc_task_receipts(operation_id,binding_id,task_id,run_id,attempt,lease_generation,kind,request_digest,receipt,committed_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, r.OperationID, r.BindingID, r.TaskRef, r.Run.RunID, r.Run.Attempt, r.Run.Lease.Generation, r.Kind, r.Digest, raw, timefmt.Format(time.Now().UTC()))
	return r, err
}
func RequireAdhocGuard(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams) (string, error) {
	q, err := completionSQL(store)
	if err != nil {
		return "", err
	}
	i := p.Intent
	a := i.Authority
	// The stored locator is attachment evidence, not a path reconstructed from
	// caller input. Match the immutable authority/run/lease binding instead.
	var phase string
	err = q.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_guards WHERE task_id=? AND binding_id=? AND reservation_id=? AND authority_id=? AND run_id=? AND attempt=? AND lease_token=? AND lease_generation=? AND actor_id=? AND source_root=?`, a.TaskRef, i.BindingID, i.ReservationID, a.AuthorityID, a.Run.RunID, a.Run.Attempt, a.Run.Lease.Token, a.Run.Lease.Generation, i.ActorID, a.SourceRoot).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		err = model.ErrConflict
	}
	return phase, err
}
func ReserveAdhocGuard(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams, locator string) error {
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	a, i := p.Intent.Authority, p.Intent
	if err := checkAdhocReservationAvailable(ctx, store, a.TaskRef); err != nil {
		return err
	}
	receipt, err := json.Marshal(daemonproto.TaskAdhocReceipt{Version: 1, OperationID: p.Operation.ID, BindingID: i.BindingID, ReservationID: i.ReservationID, TaskRef: a.TaskRef, ActorID: i.ActorID, StoreID: i.StoreID, Run: a.Run, Kind: "reserve", Digest: p.Operation.Digest, Phase: "reserved"})
	if err != nil {
		return err
	}
	result, err := q.ExecContext(ctx, `INSERT INTO adhoc_task_guards(task_id,binding_id,reservation_id,authority_id,authority_locator,run_id,attempt,lease_token,lease_generation,actor_id,source_root,request_digest,phase,receipt) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'reserved',?) ON CONFLICT DO NOTHING`, a.TaskRef, i.BindingID, i.ReservationID, a.AuthorityID, locator, a.Run.RunID, a.Run.Attempt, a.Run.Lease.Token, a.Run.Lease.Generation, i.ActorID, a.SourceRoot, p.Operation.Digest, receipt)
	if err != nil {
		return err
	}
	inserted, err := result.RowsAffected()
	if err == nil && inserted == 0 {
		return fmt.Errorf("ad hoc task guard already exists: %w", model.ErrConflict)
	}
	return err
}
func SetAdhocGuardPhase(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams, phase string) error {
	if _, err := RequireAdhocGuard(ctx, store, p); err != nil {
		return err
	}
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE adhoc_task_guards SET phase=? WHERE binding_id=?`, phase, p.Intent.BindingID)
	return err
}
func ReleaseAdhocGuard(ctx context.Context, store storage.Store, p daemonproto.TaskAdhocParams) error {
	if _, err := RequireAdhocGuard(ctx, store, p); err != nil {
		return err
	}
	return releaseAdhocTask(ctx, store, p.Intent.Authority.TaskRef, p.Intent.BindingID, p.Intent.ActorID)
}
