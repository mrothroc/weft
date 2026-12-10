package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"wefthq.dev/weft/core/jsonstrict"
)

// maintenancePrerequisite is a read-only observation, not a reservation. M0
// must call the export again while the shared file writer is reserved and keep
// that reservation continuously through installation of its owner's fence.
func (s *Store) maintenancePrerequisite(ctx context.Context) (clear bool, err error) {
	db, err := s.openMaintenanceExport(ctx)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, err
	}
	defer func() {
		e := tx.Rollback()
		if !errors.Is(e, sql.ErrTxDone) {
			err = errors.Join(err, e)
		}
	}()
	return maintenancePrerequisiteOn(ctx, tx)
}
func maintenancePrerequisiteOn(ctx context.Context, tx *sql.Tx) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT state FROM dispatch_enqueue_submissions ORDER BY run_id`)
	if err != nil {
		return false, err
	}
	states := [][]byte{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		states = append(states, raw)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, raw := range states {
		var v submissionControl
		if err = jsonstrict.Decode(raw, &v); err != nil {
			return false, err
		}
		if v.RecoveryID != "" {
			return false, nil
		}
		effect, exists := v.Effects["resolve"]
		if !exists {
			continue
		}
		// Provider-native settlement remains a separate supported owner protocol.
		// Unknown origins do not establish an acknowledged local occurrence.
		if effect.Origin != "operator" && effect.Origin != atomicResolutionOrigin {
			return false, nil
		}
		if v.Outcome != "accepted" || v.Provider == nil || v.Sealed || effect.State != "ack" || effect.ID == "" || effect.Generation > v.Generation || effect.Generation < 0 || v.Generation < 0 {
			return false, nil
		}
		var command struct {
			Version                     int
			EscalationID, Answer, Actor string
		}
		if err = jsonstrict.Decode(effect.Command, &command); err != nil {
			return false, err
		}
		original, e := atomicResolutionCommand(command.EscalationID, command.Answer, command.Actor)
		if e != nil {
			return false, e
		}
		if command.Version != 1 || command.EscalationID != v.Provider.Binding.EscalationID || effect.Digest != digest(original) || string(original) != string(effect.Command) {
			return false, nil
		}
	}
	return true, nil
}
