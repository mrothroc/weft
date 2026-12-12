package sqlite

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/sqliteguard"
)

type OpenOption func(*openOptions)

type openOptions struct {
	maintenance  bool
	existingOnly bool
	project      projectOpenAdmission
	initialize   func(context.Context, *sql.DB) error
}

// WithExistingFile requires an existing database. Ordinary migrations use the
// request context when this option is selected.
func WithExistingFile() OpenOption { return func(o *openOptions) { o.existingOnly = true } }

// WithDecisionMigrationAccess is reserved for the owner maintenance adapter.
// It opens only an existing current schema and skips every ordinary repair.
func WithDecisionMigrationAccess() OpenOption          { return func(o *openOptions) { o.maintenance = true } }
func (s *SQLiteStore) DecisionMaintenanceHandle() bool { return s.maintenance }
func (s *SQLiteStore) verifyDecisionMaintenanceOpen() error {
	version, err := s.readStoredSchemaVersion()
	if err != nil {
		return err
	}
	if version != SchemaVersion {
		return &SchemaVersionMismatchError{Have: version, Want: SchemaVersion}
	}
	tx, err := beginStoreTx(context.Background(), s.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = verifyDispatchSchema(tx.Tx, decisionMigrationDDL, ""); err != nil {
		return err
	}
	_, err = sqliteguard.NewOwner(s.db, sqliteguard.Config{Control: "decision_migration_control"}).StateOn(context.Background(), tx.Tx)
	return err
}

// WithOpenInitializer runs the plugin's cohabitation migrations before the
// store is published, under the same context as SQLite initialization.
func WithOpenInitializer(initialize func(context.Context, *sql.DB) error) OpenOption {
	return func(o *openOptions) { o.initialize = initialize }
}
