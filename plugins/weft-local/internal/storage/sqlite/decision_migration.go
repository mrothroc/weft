package sqlite

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DecisionMigrationOwner = (*SQLiteStore)(nil)

func (s *SQLiteStore) migrationOwner() *sqliteguard.Owner {
	return sqliteguard.NewOwner(s.db, s.m0Config())
}
func (s *SQLiteStore) migrationConfig() sqliteguard.Config {
	return sqliteguard.Config{Control: "decision_migration_control", Records: "decision_migration_records", Receipts: "decision_migration_receipts", Verify: func(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) error {
		namespace, err := queueDedupNamespace(ctx, c)
		if err != nil {
			return err
		}
		if p.ProviderNamespace != namespace || p.RepoRoot != s.projectRoot {
			return sqliteguard.ErrConflict
		}
		return nil
	}}
}
func (s *SQLiteStore) DecisionMigrationState(ctx context.Context) (storage.DecisionMigrationState, error) {
	return s.migrationOwner().State(ctx)
}
func (s *SQLiteStore) BeginDecisionMigration(ctx context.Context, p storage.DecisionMigrationPlan) (storage.DecisionMigrationSession, error) {
	return s.migrationOwner().Begin(ctx, p)
}
