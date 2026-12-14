package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"wefthq.dev/weft/internal/sqliteguard"
)

const decisionMigrationDDL = `CREATE TABLE decision_migration_control (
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
CREATE TABLE decision_migration_records (
 migration_id TEXT NOT NULL, source_identity TEXT NOT NULL, source_kind TEXT NOT NULL,
 source_id TEXT NOT NULL, decision_id TEXT NOT NULL, source_ordinal INTEGER NOT NULL,
 original BLOB NOT NULL CHECK(json_valid(original)),
 PRIMARY KEY(migration_id,source_identity,source_kind,source_id)
);
CREATE TABLE decision_migration_receipts (
 migration_id TEXT NOT NULL, step_id TEXT NOT NULL, epoch INTEGER NOT NULL,
 kind TEXT NOT NULL, target_id TEXT NOT NULL, command_digest TEXT NOT NULL,
 original BLOB NOT NULL CHECK(json_valid(original)),
 PRIMARY KEY(migration_id,step_id)
);`

// Register the current owner's extension without amending the released runner
// or its registry prefix. Historical migration bodies remain immutable.
func init() {
	migrationSteps = append(migrationSteps, declareMigration(70, 71, migrateV70ToV71, preservesTables))
}

// RegisteredSchemaVersion is the head of the executable migration registry.
func RegisteredSchemaVersion() int { return migrationSteps[len(migrationSteps)-1].to }

// RefuseNewerSchema is the version guard shared by store openers. An opener's
// compiled expected version remains independent of the database it inspects.
func RefuseNewerSchema(have, want int) error {
	if have > want {
		return &SchemaVersionMismatchError{Have: have, Want: want}
	}
	return nil
}

func migrateV70ToV71(tx *sql.Tx) error {
	if err := ensureDispatchSchema(tx, decisionMigrationDDL, ""); err != nil {
		return err
	}
	// Initialization is allowed only before this owner has ever been installed.
	var installed string
	err := tx.QueryRow(`SELECT value FROM _weft_meta WHERE key='decision_migration_installed'`).Scan(&installed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var count int
	if err = tx.QueryRow(`SELECT count(*) FROM decision_migration_control`).Scan(&count); err != nil {
		return err
	}
	if count == 0 {
		if installed != "" {
			return errors.New("decision migration control evidence missing")
		}
		if _, err = tx.Exec(`INSERT INTO decision_migration_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'legacy',0,'','','','','','{}')`); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`INSERT OR IGNORE INTO _weft_meta(key,value) VALUES('decision_migration_installed','1')`); err != nil {
		return err
	}
	return installDecisionMigrationFences(tx)
}

func installDecisionMigrationFences(tx *sql.Tx) error {
	// One catalog snapshot avoids a full sqlite_master scan for every table and
	// operation on every open. The caller holds the schema writer transaction.
	rows, err := tx.Query(`SELECT type,name,CASE WHEN type='trigger' THEN sql END FROM sqlite_master WHERE type='table' OR (type='trigger' AND name GLOB 'decision_maintenance_*') ORDER BY name`)
	if err != nil {
		return err
	}
	var names []string
	definitions := make(map[string]string)
	for rows.Next() {
		var kind, name string
		var ddl sql.NullString
		if err = rows.Scan(&kind, &name, &ddl); err != nil {
			_ = rows.Close()
			return err
		}
		if kind == "trigger" {
			definitions[name] = ddl.String
			continue
		}
		if strings.HasPrefix(name, "sqlite_") || strings.HasPrefix(name, "decision_migration_") || strings.HasPrefix(name, "_weft_plugin_") {
			continue
		}
		names = append(names, name)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	var missing strings.Builder
	for _, name := range names {
		for _, fence := range decisionMigrationFences(name) {
			if actual, ok := definitions[fence.name]; ok {
				if actual != fence.definition && normalizedDispatchDDL(actual) != normalizedDispatchDDL(fence.definition) {
					return fmt.Errorf("incompatible dispatch lifecycle schema: %s", fence.name)
				}
			} else {
				missing.WriteString(fence.definition)
				missing.WriteString(";\n")
			}
		}
	}
	if missing.Len() != 0 {
		_, err = tx.Exec(missing.String())
	}
	return err
}

func (s *SQLiteStore) repairDecisionMigrationSchema(ctx context.Context) error {
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = migrateV70ToV71(tx.Tx); err != nil {
		return err
	}
	return tx.Commit()
}
func checkDecisionMigrationOpen(db *sql.DB) error {
	return checkDecisionMigrationOpenOn(context.Background(), db)
}

func checkDecisionMigrationOpenOn(ctx context.Context, q querier) error {
	ctx = sqliteguard.OwnerReadContext(ctx)
	var exists bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='decision_migration_control' AND type='table')`).Scan(&exists); err != nil {
		return err
	}
	if exists {
		state, err := sqliteguard.NewOwner(nil, sqliteguard.Config{Control: "decision_migration_control"}).StateOn(ctx, q)
		if err == nil {
			if state.Phase != "legacy" {
				return &sqliteguard.MaintenanceError{Reason: "owner_unavailable"}
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return sqliteguard.OwnerReadError(err)
		}
	}
	meta, err := schemaMetadataExists(ctx, q)
	if err != nil {
		return err
	}
	if !meta && !exists {
		return nil
	}
	// A genuinely uninstalled historical owner can bootstrap. Proof that the
	// owner was already installed survives a rewind of the schema stamp.
	var uninstalled bool
	if err := q.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER)<71 AND NOT EXISTS(SELECT 1 FROM _weft_meta WHERE key='decision_migration_installed') FROM _weft_meta WHERE key='schema_version'`).Scan(&uninstalled); err != nil {
		return sqliteguard.OwnerReadError(err)
	} else if uninstalled {
		return nil
	}
	return &sqliteguard.MaintenanceError{Reason: "state_unavailable"}
}
