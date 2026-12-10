package weftlocal

import (
	"context"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// MigrationPlan and its opaque session are administrative Go composition ports,
// never daemon methods or worker-supplied activation authority.
type MigrationPlan = storage.DecisionMigrationPlan
type MigrationState = storage.DecisionMigrationState
type MigrationSession = storage.DecisionMigrationSession
type MigrationMapping = storage.DecisionMigrationMapping
type MigrationRecord = storage.DecisionMigrationRecord
type MigrationReceipt = storage.DecisionMigrationReceipt

type MigrationOwner interface {
	BeginDecisionMigration(context.Context, MigrationPlan) (MigrationSession, error)
	DecisionMigrationState(context.Context) (MigrationState, error)
	Close() error
}
type decisionMaintenanceOwner struct{ storage.DecisionMigrationOwner }

func OpenDecisionMigrationOwner(path, root string) (MigrationOwner, error) {
	store, err := storeinit.OpenSQLite(path, root, false, sqlite.WithDecisionMigrationAccess())
	if err != nil {
		return nil, err
	}
	owner, ok := store.(storage.DecisionMigrationOwner)
	if !ok {
		_ = store.Close()
		return nil, &ProtocolError{Code: "INTERNAL", Message: "maintenance owner unavailable"}
	}
	return &decisionMaintenanceOwner{owner}, nil
}
