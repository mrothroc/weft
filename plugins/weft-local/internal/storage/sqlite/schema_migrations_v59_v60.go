package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"strings"
)

// Reference copies and task receipts only: core owns every grant clock/counter.
const adhocTaskSchemaV60DDL = `CREATE TABLE adhoc_task_guards (
    task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE RESTRICT,
    binding_id TEXT NOT NULL UNIQUE,
    reservation_id TEXT NOT NULL UNIQUE,
    authority_id TEXT NOT NULL,
    authority_locator TEXT NOT NULL,
    run_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    lease_token TEXT NOT NULL,
    lease_generation TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    source_root TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    phase TEXT NOT NULL CHECK(phase IN ('reserved','active','closing','held')),
    receipt BLOB NOT NULL
);
CREATE TABLE adhoc_task_receipts (
    operation_id TEXT PRIMARY KEY,
    binding_id TEXT NOT NULL,
    task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    attempt INTEGER NOT NULL CHECK(typeof(attempt)='integer' AND attempt>0),
    lease_generation TEXT NOT NULL,
    kind TEXT NOT NULL,
    request_digest TEXT NOT NULL,
    receipt BLOB NOT NULL,
    committed_at TEXT NOT NULL
);
CREATE INDEX adhoc_task_receipts_binding
    ON adhoc_task_receipts(binding_id,operation_id);
CREATE UNIQUE INDEX adhoc_task_receipts_single_terminal
    ON adhoc_task_receipts(binding_id)
    WHERE kind IN ('complete','fail','escalate');
`

func recordAdhocStoreIdentity(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT INTO _weft_meta(key,value) VALUES('adhoc_store_id',?) ON CONFLICT(key) DO NOTHING`, uuid.NewString())
	return err
}
func migrateV59ToV60(tx *sql.Tx) error {
	// Historical downgrade fixtures and interrupted upgrades may already carry
	// current tables. Accept only our exact closed DDL, never a foreign collision.
	for _, statement := range strings.Split(adhocTaskSchemaV60DDL, ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		fields := strings.Fields(statement)
		kind, name := "table", fields[2]
		if fields[1] == "INDEX" {
			kind = "index"
		}
		if fields[1] == "UNIQUE" {
			kind = "index"
			name = fields[3]
		}
		var actual string
		err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type=? AND name=?`, kind, name).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		// Replaying an older stamp may encounter the exact current guard shape.
		// The v64 step still verifies the complete retained v2 ledger and trigger.
		if name == "adhoc_task_guards" && normalizedDispatchDDL(actual) == normalizedDispatchDDL(adhocReferenceGuardDDL) {
			continue
		}
		if strings.Join(strings.Fields(actual), " ") != strings.Join(strings.Fields(statement), " ") {
			return fmt.Errorf("incompatible coordination schema for %s", name)
		}
	}
	return recordAdhocStoreIdentity(tx)
}
