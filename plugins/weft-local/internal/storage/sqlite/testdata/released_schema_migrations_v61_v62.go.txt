package sqlite

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Lifetime evidence deliberately has no cascading task or queue foreign key.
const dispatchLifecycleTablesDDL = `CREATE TABLE dispatch_session_reservations (
 preparation_id TEXT PRIMARY KEY, request_digest TEXT NOT NULL,
 request BLOB NOT NULL, provider_namespace TEXT NOT NULL,
 task_id TEXT NOT NULL, repo_root TEXT NOT NULL, session_id TEXT NOT NULL UNIQUE,
 ownership_token TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL CHECK(state IN ('reserved','bound','transferred','released','abandoned')),
 run_id TEXT, abandon_effect_id TEXT UNIQUE,
 created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
 CHECK((state IN ('bound','transferred','abandoned')) = (run_id IS NOT NULL)),
 CHECK((state='abandoned') = (abandon_effect_id IS NOT NULL))
);
CREATE UNIQUE INDEX dispatch_reservation_slot
 ON dispatch_session_reservations(task_id,repo_root)
 WHERE state IN ('reserved','bound');
CREATE TABLE dispatch_lifecycle_handles (
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>0), claim_id TEXT NOT NULL,
 handle_token TEXT NOT NULL UNIQUE, binding BLOB NOT NULL, binding_digest TEXT NOT NULL,
 run_id TEXT NOT NULL, provider_namespace TEXT NOT NULL, task_id TEXT NOT NULL,
 owns_task INTEGER NOT NULL DEFAULT 0 CHECK(owns_task IN (0,1)),
 phase TEXT NOT NULL CHECK(phase IN ('open','rejecting','rejected','accepted')),
 updated_at TEXT NOT NULL,
 PRIMARY KEY(authority_id,authority_scope,operation_key),
 CHECK(owns_task=0 OR phase IN ('open','rejecting'))
);
CREATE UNIQUE INDEX dispatch_lifecycle_task_owner
 ON dispatch_lifecycle_handles(task_id) WHERE owns_task=1;
CREATE TABLE dispatch_lifecycle_receipts (
 authority_id TEXT NOT NULL, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 run_id TEXT NOT NULL, effect_kind TEXT NOT NULL
 CHECK(effect_kind IN ('reopen','restore','abandon','seal_rejected','acceptance')),
 effect_id TEXT NOT NULL UNIQUE, command_digest TEXT NOT NULL,
 applied_generation INTEGER NOT NULL CHECK(applied_generation>0),
 binding BLOB NOT NULL, request_digest TEXT NOT NULL,
 receipt BLOB NOT NULL, acknowledged_at TEXT NOT NULL,
 PRIMARY KEY(authority_id,authority_scope,operation_key,run_id,effect_kind)
);`

const dispatchTaskDeleteTriggerDDL = `CREATE TRIGGER dispatch_task_delete_guard BEFORE DELETE ON tasks
WHEN EXISTS (SELECT 1 FROM dispatch_lifecycle_handles h
             WHERE h.task_id=OLD.id AND h.owns_task=1)
 OR EXISTS (
   SELECT 1 FROM dispatch_session_reservations r WHERE r.task_id=OLD.id AND (
     r.state IN ('reserved','bound') OR
     (r.state='transferred' AND (
       EXISTS (SELECT 1 FROM work_sessions s
               WHERE s.id=r.session_id AND s.status='active') OR
       EXISTS (SELECT 1 FROM task_queue q
               WHERE q.task_id=OLD.id AND q.run_id=r.run_id
                 AND q.status IN ('pending','leased'))
     ))
   )
 )
BEGIN SELECT RAISE(ABORT,'dispatch_lifecycle_busy'); END;`

const dispatchLifecycleSchemaDDL = dispatchLifecycleTablesDDL + dispatchTaskDeleteTriggerDDL

func migrateV61ToV62(tx *sql.Tx) error {
	execution, err := hasDispatchExecutionHandle(tx)
	if err != nil {
		return err
	}
	// A host may stamp an older version onto an already upgraded local store.
	// Preserve its known successor shape; validate every object before accepting it.
	if execution {
		return ensureDispatchSchema(tx, dispatchExecutionAllTablesDDL, dispatchExecutionDeleteTriggerDDL)
	}
	return ensureDispatchSchema(tx, dispatchLifecycleTablesDDL, dispatchTaskDeleteTriggerDDL)
}

func normalizedDispatchDDL(statement string) string {
	return strings.Join(strings.Fields(statement), " ")
}

func ensureDispatchSchema(tx *sql.Tx, tables, trigger string) error {
	return checkDispatchSchema(tx, tables, trigger, true)
}

func verifyDispatchSchema(tx *sql.Tx, tables, trigger string) error {
	return checkDispatchSchema(tx, tables, trigger, false)
}

func checkDispatchSchema(tx *sql.Tx, tables, trigger string, install bool) error {
	statements := strings.Split(tables, ";")
	statements = append(statements, strings.TrimSuffix(strings.TrimSpace(trigger), ";"))
	for _, statement := range statements {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		fields := strings.Fields(statement)
		kind, name := strings.ToLower(fields[1]), fields[2]
		if fields[1] == "UNIQUE" {
			kind, name = "index", fields[3]
		}
		var actual string
		err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type=? AND name=?`, kind, name).Scan(&actual)
		if errors.Is(err, sql.ErrNoRows) {
			if !install {
				return fmt.Errorf("missing protocol receipt schema: %s", name)
			}
			if _, err := tx.Exec(statement); err != nil {
				return fmt.Errorf("install dispatch lifecycle schema: %w", err)
			}
		} else if err != nil {
			return err
		} else if normalizedDispatchDDL(actual) != normalizedDispatchDDL(statement) {
			return fmt.Errorf("incompatible dispatch lifecycle schema: %s", name)
		}
	}
	return nil
}
