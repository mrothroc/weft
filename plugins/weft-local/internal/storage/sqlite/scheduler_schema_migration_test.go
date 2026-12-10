package sqlite

import (
	"path/filepath"
	"strconv"
	"testing"
)

// Independently captured from git show 3e2e3d773, not the replacement DDL.
const schedulerHistoricalLedgerDDL = `CREATE TABLE dispatch_session_reservations (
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
);CREATE TRIGGER dispatch_task_delete_guard BEFORE DELETE ON tasks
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

func TestSchedulerFencing_HistoricalLedgerMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"DROP TRIGGER dispatch_task_delete_guard", "DROP TABLE dispatch_lifecycle_handles", "DROP TABLE dispatch_lifecycle_receipts", "DROP TABLE dispatch_session_reservations", schedulerHistoricalLedgerDDL} {
		if _, err = s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	specs := map[string]tableSentinelSpec{
		"dispatch_lifecycle_handles":    {overrides: map[string]string{"generation": "31", "owns_task": "1", "phase": "rejecting"}},
		"dispatch_lifecycle_receipts":   {overrides: map[string]string{"applied_generation": "17", "effect_kind": "restore"}},
		"dispatch_session_reservations": {overrides: map[string]string{"state": "abandoned", "run_id": "historic-run", "abandon_effect_id": "historic-abandon"}},
	}
	columns := map[string][]columnTuple{}
	values := map[string]map[string]string{}
	for table, spec := range specs {
		columns[table] = pragmaTableColumns(t, s.db, table)
		seedSentinelRow(t, s.db, table, spec)
		values[table] = selectColumnValues(t, s.db, table, columns[table])
	}
	ns, err := queueDedupNamespace(t.Context(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE _weft_meta SET value='62' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		s, err = New(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		for table, cols := range columns {
			assertEveryColumnPreserved(t, "historical production upgrade", s.db, table, cols, values[table])
		}
		actual, e := queueDedupNamespace(t.Context(), s.db)
		if e != nil || actual != ns {
			t.Fatal("migration reset provider namespace", e)
		}
		var version string
		if err = s.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != strconv.Itoa(SchemaVersion) {
			t.Fatal(version, err)
		}
		for _, name := range []string{"dispatch_lifecycle_task_owner", "dispatch_execution_task_head", "dispatch_task_delete_guard", "dispatch_reservation_slot"} {
			var ddl string
			if err = s.db.QueryRow("SELECT sql FROM sqlite_master WHERE name=?", name).Scan(&ddl); err != nil || ddl == "" {
				t.Fatal("migration lost index/trigger", name, err)
			}
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
