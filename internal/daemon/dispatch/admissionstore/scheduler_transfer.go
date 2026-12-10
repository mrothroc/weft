package admissionstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// SchedulerTransferIntent is reconstructed from the persisted preparation and
// current target epoch. No source capture is supplied by a stale caller.
func (s *Store) SchedulerTransferIntent(ctx context.Context, r Record, epoch daemonproto.DispatchLifecycleReadParams) (out daemonproto.SchedulerDispatchTransferParams, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if r.Kind != "scheduler" {
			return ErrConflict
		}
		if _, err := s.checkProviderEpoch(ctx, c, r, epoch); err != nil {
			return err
		}
		_, p, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		request, err := decodePreparationRequest(p.id, p.namespace, p.begin)
		if err != nil {
			return err
		}
		slot, err := schedulerCapacityForSelection(ctx, c, r.Scope, r.Key, request.Scheduler)
		if err != nil {
			return err
		}
		if slot.RunID != r.Run.RunID || slot.ProviderAdmissionKey != r.ProviderAdmissionKey || slot.State != "candidate" {
			return ErrSchedulerCapacityFence
		}
		out = daemonproto.SchedulerDispatchTransferParams{Version: 1, Origin: request.Scheduler.Origin, Source: request.Scheduler.Source, Target: daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: epoch.Binding, Generation: epoch.Handle.Generation, ClaimID: epoch.Handle.ClaimID, OwnershipToken: p.token, ExpectedProviderNamespace: p.namespace}, EffectID: fmt.Sprintf("scheduler-transfer:v1:%x", sha256.Sum256([]byte(r.Run.RunID)))}
		out.CommandDigest, err = daemonproto.SchedulerDispatchTransferDigest(out)
		return err
	})
	return out, err
}

func (s *Store) SchedulerPreparation(ctx context.Context, r Record) (out daemonproto.SchedulerDispatchPreparation, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if r.Kind != "scheduler" {
			return ErrConflict
		}
		_, p, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		out, err = decodePreparationRequest(p.id, p.namespace, p.begin)
		return err
	})
	return out, err
}
