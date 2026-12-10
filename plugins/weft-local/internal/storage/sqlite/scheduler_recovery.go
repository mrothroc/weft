package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Task-id recovery is a distinct provider-owned admission. Discovery never
// lends a holder proof: the common current writer decides again before release.
func (s *SQLiteStore) RecoverSchedulerTask(ctx context.Context, id string, now func() time.Time, release func(storage.Store) error) (handled bool, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if err := dispatchReservationWriter(ctx, t.tx, ""); err != nil {
			return err
		}
		h, e := t.executionHead(ctx, id)
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		if e != nil {
			return e
		}
		handled = true
		if h.holder != "scheduler" {
			return nil
		}
		var a daemonproto.SchedulerAcquisition
		if e = json.Unmarshal(h.binding, &a); e != nil {
			return e
		}
		a.Lease.Token = h.handle.Token
		a.Lease.Generation = h.handle.Generation
		a.AcquisitionID = h.handle.ClaimID
		_, e = t.updateSchedulerAcquisition(ctx, a, "recover", 0, now, release)
		return e
	})
	return handled, err
}
func (s *SQLiteStore) SchedulerRecoveryCandidates(ctx context.Context, now time.Time) ([]daemonproto.SchedulerAcquisition, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT binding,handle_token,claim_id,generation FROM dispatch_lifecycle_handles INDEXED BY dispatch_scheduler_expiry WHERE authority_kind='task_execution' AND holder_kind='scheduler' AND expires_at<=? ORDER BY task_id`, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []daemonproto.SchedulerAcquisition
	for rows.Next() {
		var a daemonproto.SchedulerAcquisition
		var raw []byte
		var token, claim string
		var generation int64
		if err = rows.Scan(&raw, &token, &claim, &generation); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &a); err != nil {
			return nil, err
		}
		a.Lease.Token = token
		a.Lease.Generation = strconv.FormatInt(generation, 10)
		a.AcquisitionID = claim
		out = append(out, a)
	}
	return out, rows.Err()
}
