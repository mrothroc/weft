package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// SchedulerAdmission reads the exact run bound to a persisted reservation.
// It cannot retarget an old reservation onto a current same-key successor.
func (s *Store) SchedulerAdmission(ctx context.Context, slot SchedulerCapacityRecord) (out Record, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		currentSlot, e := readSchedulerCapacity(ctx, c, slot.Request.ReservationID)
		if e != nil {
			return e
		}
		if !capacityExpected(currentSlot, slot) || slot.RunID == "" {
			return ErrSchedulerCapacityFence
		}
		var input string
		if e = c.QueryRowContext(ctx, `SELECT input_digest FROM dispatch_admissions WHERE authority_scope=? AND operation_key=? AND run_id=? AND provider_admission_key=?`, slot.Scope, slot.Key, slot.RunID, slot.ProviderAdmissionKey).Scan(&input); e != nil {
			return e
		}
		out, e = readRecord(ctx, c, slot.Scope, slot.Key, input)
		if e != nil {
			return e
		}
		state, e := loadSubmission(ctx, c, out)
		if e != nil {
			return e
		}
		out.ObservedRecoveryGeneration = state.Generation
		return nil
	})
	return out, err
}

// UnpublishedSchedulerPreparations returns frozen original requests for cleanup,
// including an intent whose reserve reply was lost.
func (s *Store) UnpublishedSchedulerPreparations(ctx context.Context, slot SchedulerCapacityRecord) (out []json.RawMessage, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) (queryErr error) {
		current, e := readSchedulerCapacity(ctx, c, slot.Request.ReservationID)
		if e != nil {
			return e
		}
		if !capacityExpected(current, slot) || slot.RunID != "" {
			return ErrSchedulerCapacityFence
		}
		if slot.Scope == "" {
			return nil
		}
		rows, e := c.QueryContext(ctx, `SELECT preparation_id,namespace,begin_request FROM dispatch_preparations WHERE authority_scope=? AND operation_key=? AND operation_kind='scheduler' AND phase IN ('intent','reserved','release_pending') ORDER BY preparation_id`, slot.Scope, slot.Key)
		if e != nil {
			return e
		}
		defer func() { queryErr = errors.Join(queryErr, rows.Close()) }()
		for rows.Next() {
			var id, ns string
			var raw []byte
			if e = rows.Scan(&id, &ns, &raw); e != nil {
				return e
			}
			request, e := decodePreparationRequest(id, ns, raw)
			if e != nil {
				return e
			}
			if request.Scheduler == nil || slot.LeaseReceipt == nil || request.Scheduler.Source != slot.LeaseReceipt.Grant.Acquisition {
				return ErrSchedulerCapacityFence
			}
			raw, e = json.Marshal(request)
			if e != nil {
				return e
			}
			out = append(out, raw)
		}
		return rows.Err()
	})
	return out, err
}

func safeReleasedSchedulerCapacity(ctx context.Context, c *sql.Conn, r SchedulerCapacityRecord) bool {
	if r.RunID == "" {
		var pending int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_preparations WHERE authority_scope=? AND operation_key=? AND phase IN ('intent','reserved','release_pending')`, r.Scope, r.Key).Scan(&pending); err != nil || pending != 0 {
			return false
		}
		return true
	}
	// A published candidate has its own exact preparation and compensated
	// provider receipt. A later R2 preparation for the same key cannot change
	// the safety of this immutable R1 retirement.
	var input string
	if err := c.QueryRowContext(ctx, `SELECT input_digest FROM dispatch_admissions WHERE authority_scope=? AND operation_key=? AND run_id=? AND provider_admission_key=?`, r.Scope, r.Key, r.RunID, r.ProviderAdmissionKey).Scan(&input); err != nil {
		return false
	}
	record, err := readRecord(ctx, c, r.Scope, r.Key, input)
	if err != nil {
		return false
	}
	state, err := loadSubmission(ctx, c, record)
	return err == nil && state.Compensated() && state.RecoveryID == ""
}
