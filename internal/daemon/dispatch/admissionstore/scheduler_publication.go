package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// The active association is selected by occurrence and the persisted original
// capture. A delayed R1 preparation cannot attach a later R2, even for the same O.
func schedulerCapacityForSelection(ctx context.Context, c *sql.Conn, scope, key string, selection *daemonproto.SchedulerDispatchSelection) (SchedulerCapacityRecord, error) {
	if selection == nil || !daemonproto.ValidSchedulerDispatchSelection(*selection) || selection.Origin.AdmissionKey != key {
		return SchedulerCapacityRecord{}, ErrSchedulerCapacityFence
	}
	var id string
	err := c.QueryRowContext(ctx, `SELECT reservation_id FROM dispatch_scheduler_capacity WHERE authority_scope=? AND operation_key=? AND occurrence_id=? AND provider_namespace=? AND repo_root=? AND retired_at IS NULL`, scope, key, selection.Origin.OccurrenceID, selection.Origin.ProviderNamespace, selection.Origin.RepoRoot).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return SchedulerCapacityRecord{}, ErrSchedulerCapacityFence
	}
	if err != nil {
		return SchedulerCapacityRecord{}, err
	}
	r, err := readSchedulerCapacity(ctx, c, id)
	if err != nil {
		return r, err
	}
	if r.LeaseReceipt == nil || r.LeaseReceipt.Grant == nil || r.LeaseReceipt.GrantState != "ready" || !reflect.DeepEqual(r.LeaseReceipt.Grant.Acquisition, selection.Source) {
		return r, ErrSchedulerCapacityFence
	}
	return r, nil
}

func publishSchedulerCapacity(ctx context.Context, c *sql.Conn, r Record, preparationID string) error {
	p, err := readPreparation(ctx, c, preparationID)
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
	if slot.State != "selected" || slot.RunID != "" {
		return ErrSchedulerCapacityFence
	}
	result, err := c.ExecContext(ctx, `UPDATE dispatch_scheduler_capacity SET run_id=?,provider_admission_key=?,state='candidate',revision=revision+1 WHERE reservation_id=? AND revision=? AND retired_at IS NULL AND state='selected'`, r.Run.RunID, r.ProviderAdmissionKey, slot.Request.ReservationID, slot.Revision)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrSchedulerCapacityFence
	}
	return nil
}

// SchedulerCapacityForAdmission never locates an active successor by key alone.
// Its exact current run/provider binding must match the published reservation.
func (s *Store) SchedulerCapacityForAdmission(ctx context.Context, r Record) (out SchedulerCapacityRecord, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := current(ctx, c, r); err != nil {
			return err
		}
		var id string
		err := c.QueryRowContext(ctx, `SELECT reservation_id FROM dispatch_scheduler_capacity WHERE authority_scope=? AND operation_key=? AND run_id=? AND provider_admission_key=?`, r.Scope, r.Key, r.Run.RunID, r.ProviderAdmissionKey).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSchedulerCapacityFence
		}
		if err != nil {
			return err
		}
		out, err = readSchedulerCapacity(ctx, c, id)
		return err
	})
	return out, err
}

func validSchedulerRejectedCapacity(ctx context.Context, c *sql.Conn, r SchedulerCapacityRecord, proof SchedulerRejectionProof) bool {
	rejected := proof.Snapshot
	raw, err := json.Marshal(rejected)
	if err != nil {
		return false
	}
	rejected, err = daemonproto.DecodeDispatchLifecycleReadResult(raw)
	if err != nil || rejected.Phase != "rejected" || r.RunID == "" || r.LeaseReceipt == nil || r.LeaseReceipt.Grant == nil {
		return false
	}
	receipt := proof.Transfer
	body, e := json.Marshal(receipt)
	if e != nil {
		return false
	}
	if _, e = daemonproto.DecodeSchedulerDispatchTransferReceipt(body); e != nil || receipt.Binding != rejected.Binding {
		return false
	}
	b := rejected.Binding
	if b.RunID != r.RunID || b.ProviderAdmissionKey != r.ProviderAdmissionKey || b.Scope != r.Scope || b.AdmissionKey != r.Key || b.RepoRoot != r.Request.RepoRoot || rejected.ProviderNamespace != r.Request.ProviderNamespace || receipt.Origin.OccurrenceID != r.OccurrenceID || receipt.Source != r.LeaseReceipt.Grant.Acquisition {
		return false
	}
	var input string
	if err = c.QueryRowContext(ctx, "SELECT input_digest FROM dispatch_admissions WHERE authority_scope=? AND operation_key=? AND run_id=? AND provider_admission_key=?", r.Scope, r.Key, r.RunID, r.ProviderAdmissionKey).Scan(&input); err != nil {
		return false
	}
	record, err := readRecord(ctx, c, r.Scope, r.Key, input)
	if err != nil {
		return false
	}
	state, err := loadSubmission(ctx, c, record)
	return err == nil && state.Compensated() && state.RecoveryID == ""
}

func schedulerReplacesRetired(ctx context.Context, c *sql.Conn, r Record) error {
	var id string
	if err := c.QueryRowContext(ctx, `SELECT reservation_id FROM dispatch_scheduler_capacity WHERE authority_scope=? AND operation_key=? AND run_id=? AND provider_admission_key=?`, r.Scope, r.Key, r.Run.RunID, r.ProviderAdmissionKey).Scan(&id); err != nil {
		return err
	}
	slot, err := readSchedulerCapacity(ctx, c, id)
	if err != nil {
		return err
	}
	if slot.RetiredAt == nil || slot.Settlement == nil || (slot.Settlement.Rejected == nil && slot.Settlement.Resolved == nil && slot.Settlement.Released == nil) || !validCapacitySettlement(ctx, c, slot, *slot.Settlement) {
		return ErrSchedulerCapacityFence
	}
	return nil
}
