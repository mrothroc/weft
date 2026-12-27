package escalation

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/sqliteguard"
)

// CheckMaintenanceWriter is the shared-file owner's denial check for existing
// writers. The caller must already own the native write transaction and retain
// it through its mutation. This grants no mutation, initialization or bypass.
func CheckMaintenanceWriter(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	if err := inboxschema.CheckCatalog(ctx, q); err != nil {
		return err
	}
	var object string
	err := q.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name='escalation_owner_control'`).Scan(&object)
	if err == sql.ErrNoRows {
		version, e := storedSchemaVersion(ctx, q)
		if e != nil {
			return sqliteguard.OwnerReadError(e)
		}
		if version != 0 {
			return &sqliteguard.MaintenanceError{Reason: "state_unavailable"}
		}
		return nil
	}
	if err != nil {
		return sqliteguard.OwnerReadError(err)
	}
	if object != "table" {
		return &sqliteguard.MaintenanceError{Reason: "state_unavailable"}
	}
	state, err := sqliteguard.NewOwner(nil, sqliteguard.Config{Control: "escalation_owner_control"}).StateOn(ctx, q)
	if err != nil {
		return sqliteguard.OwnerReadError(err)
	}
	if state.Phase != "legacy" {
		id := state.Plan.ID
		if state.Plan.Maintenance != nil {
			id = state.Plan.Maintenance.Session.SessionID
		}
		return &sqliteguard.MaintenanceError{Reason: "writer_blocked", SessionID: id}
	}
	return nil
}
