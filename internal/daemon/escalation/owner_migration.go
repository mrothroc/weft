package escalation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/sqliteguard"
)

// SchemaVersion versions only this store's tables in the shared daemon file.
// Unversioned stores are version zero; unrelated store versions are not touched.
const SchemaVersion = 1

// LegacyEscalationSchemaError requires offline migration of the named table.
type LegacyEscalationSchemaError = inboxschema.LegacyEscalationSchemaError

type SchemaVersionMismatchError struct{ Have, Want int }

func (e *SchemaVersionMismatchError) Error() string {
	return fmt.Sprintf("escalation store schema v%d, opener expects v%d", e.Have, e.Want)
}
func (e *SchemaVersionMismatchError) SchemaVersions() (int, int) { return e.Have, e.Want }

const ownerMigrationDDL = `CREATE TABLE IF NOT EXISTS escalation_owner_control (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 phase TEXT NOT NULL CHECK(phase IN ('legacy','maintenance','staging','ready','active','retired')),
 epoch INTEGER NOT NULL CHECK(epoch>=0), migration_id TEXT NOT NULL,
 source_fingerprint TEXT NOT NULL, mapping_digest TEXT NOT NULL,
 provider_namespace TEXT NOT NULL, repo_root TEXT NOT NULL, plan BLOB NOT NULL CHECK(json_valid(plan)),
 permit_active INTEGER NOT NULL DEFAULT 0 CHECK(permit_active IN (0,1)),
 permit_kind TEXT NOT NULL DEFAULT '', permit_table TEXT NOT NULL DEFAULT '', permit_target TEXT NOT NULL DEFAULT '',
 CHECK((permit_active=0 AND permit_kind='' AND permit_table='' AND permit_target='') OR
 (permit_active=1 AND (permit_kind='native_runtime' OR (permit_kind='recovery' AND permit_table<>'' AND permit_target<>''))))
);
CREATE TABLE IF NOT EXISTS escalation_owner_receipts (
 migration_id TEXT NOT NULL, step_id TEXT NOT NULL, epoch INTEGER NOT NULL,
 kind TEXT NOT NULL, target_id TEXT NOT NULL, command_digest TEXT NOT NULL,
 original BLOB NOT NULL CHECK(json_valid(original)), PRIMARY KEY(migration_id,step_id)
);`

func storedSchemaVersion(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (int, error) {
	if err := inboxschema.CheckCatalog(ctx, q); err != nil {
		return 0, err
	}
	var exists int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='_decision_inbox_meta' AND type='table'`).Scan(&exists); err != nil {
		return 0, err
	}
	if exists == 0 {
		return 0, nil
	}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT value FROM _decision_inbox_meta WHERE key='schema_version'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 0 {
		return 0, errors.New("invalid escalation schema version")
	}
	return version, nil
}
func checkOwnerOpen(ctx context.Context, db *sql.DB) error {
	version, err := storedSchemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if version > SchemaVersion {
		return &SchemaVersionMismatchError{Have: version, Want: SchemaVersion}
	}
	var present int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='escalation_owner_control' AND type='table'`).Scan(&present); err != nil {
		return err
	}
	if present == 0 {
		if version != 0 {
			return &sqliteguard.MaintenanceError{Reason: "state_unavailable"}
		}
		return nil
	}
	state, err := sqliteguard.NewOwner(db, sqliteguard.Config{Control: "escalation_owner_control"}).State(ctx)
	if err != nil {
		return sqliteguard.OwnerReadError(err)
	}
	if state.Phase != "legacy" {
		return &sqliteguard.MaintenanceError{Reason: "owner_unavailable"}
	}
	return nil
}
func initializeOwnerSchema(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`) }()
	version, err := storedSchemaVersion(ctx, conn)
	if err != nil {
		return err
	}
	if version > SchemaVersion {
		return &SchemaVersionMismatchError{Have: version, Want: SchemaVersion}
	}
	// Repeat the maintenance check under the same writer as initialization.
	if version > 0 {
		s, e := sqliteguard.NewOwner(db, sqliteguard.Config{Control: "escalation_owner_control"}).StateOn(ctx, conn)
		if sqliteguard.IsContention(e) || errors.Is(e, context.DeadlineExceeded) || errors.Is(e, context.Canceled) {
			return sqliteguard.OwnerReadError(e)
		}
		if e != nil || s.Phase != "legacy" {
			return &sqliteguard.MaintenanceError{Reason: "owner_unavailable"}
		}
	}

	if _, err = conn.ExecContext(ctx, escalationSchema); err != nil {
		return err
	}
	for _, migration := range escalationColumnMigrations {
		if err = ensureEscalationColumn(schemaConnection{conn, ctx}, migration.column, migration.ddl); err != nil {
			return err
		}
	}

	if err = sqliteguard.EnsureTables(ctx, conn, ownerMigrationDDL, true); err != nil {
		return err
	}
	if version == 0 {
		if _, err = conn.ExecContext(ctx, `INSERT OR IGNORE INTO escalation_owner_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'legacy',0,'','','','','','{}')`); err != nil {
			return err
		}
	}
	for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
		name := "escalation_maintenance_" + op
		query := `CREATE TRIGGER IF NOT EXISTS ` + name + ` BEFORE ` + op + ` ON decision_inbox WHEN NOT EXISTS(SELECT 1 FROM escalation_owner_control WHERE ` + sqliteguard.LegacyPredicate + `) BEGIN SELECT RAISE(ABORT,'decision_migration_blocked'); END`
		if err = sqliteguard.EnsureDefinition(ctx, conn, query, true); err != nil {
			return err
		}
	}
	if version < SchemaVersion {
		if _, err = conn.ExecContext(ctx, `INSERT OR REPLACE INTO _decision_inbox_meta(key,value) VALUES('schema_version',?)`, strconv.Itoa(SchemaVersion)); err != nil {
			return err
		}
	}
	_, err = conn.ExecContext(ctx, `COMMIT`)
	return err
}

// MigrationOwner exposes metadata-only maintenance operations. It neither
// copies questions into the core ledger nor grants generic recovery effects.
func (s *Store) MigrationOwner() *sqliteguard.Owner {
	return sqliteguard.NewOwner(s.db, s.migrationConfig())
}
func (s *Store) migrationConfig() sqliteguard.Config {
	return sqliteguard.Config{Control: "escalation_owner_control", Receipts: "escalation_owner_receipts", VerifyReceipt: func(r sqliteguard.Receipt) error {
		if r.Kind == "import" {
			return sqliteguard.ErrConflict
		}
		var evidence struct {
			Count             int    `json:"count"`
			SourceDigest      string `json:"source_digest,omitempty"`
			DestinationDigest string `json:"destination_digest,omitempty"`
		}
		return jsonstrict.Decode(r.Original, &evidence)
	}}
}

type schemaQueries interface {
	Query(string, ...any) (*sql.Rows, error)
	Exec(string, ...any) (sql.Result, error)
}
type schemaConnection struct {
	conn *sql.Conn
	ctx  context.Context
}

func (c schemaConnection) Query(q string, args ...any) (*sql.Rows, error) {
	return c.conn.QueryContext(c.ctx, q, args...)
}
func (c schemaConnection) Exec(q string, args ...any) (sql.Result, error) {
	return c.conn.ExecContext(c.ctx, q, args...)
}

func verifyInboxTables(ctx context.Context, db *sql.DB) error {
	for _, name := range []string{HistoryTableName, MetadataTableName} {
		var kind string
		if err := db.QueryRowContext(ctx, `SELECT type FROM sqlite_master WHERE name=?`, name).Scan(&kind); err != nil {
			return err
		}
		if kind != "table" {
			return &sqliteguard.SchemaError{Object: name}
		}
	}
	return nil
}
