package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
)

func TestPoolCoordinationMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "released.db")
	db := releasedProcessSchema71(t, path)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	// Walk the registry, not a hand list, so a step another change inserts
	// below the pool step is part of the released fixture.
	for _, step := range migrationSteps {
		if step.from < 71 || step.to >= poolCoordinationSchemaVersion {
			continue
		}
		if err := step.exec(tx); err != nil {
			t.Fatalf("migrate released fixture %d->%d: %v", step.from, step.to, err)
		}
	}
	if _, err := tx.Exec(`
        UPDATE _weft_meta SET value=? WHERE key='schema_version';
        INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','project','stamp','stamp');
        INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('task','project','historical','stamp','stamp');
        INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root)
          VALUES('task','worker','queue',5,'/repo');
        INSERT INTO dispatch_lifecycle_receipts(authority_id,authority_scope,operation_key,run_id,subject_id,
          effect_slot,effect_kind,effect_id,command_digest,applied_generation,binding,request_digest,receipt,acknowledged_at)
          VALUES('provider','/repo','key','run','run','acceptance','acceptance','effect','digest',1,x'7b7d','req',x'7b7d','stamp');
    `, poolCoordinationSchemaVersion-1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	history := func(db *sql.DB) [][][]any {
		return [][][]any{
			processDrainSnapshot(t, db, "tasks", []string{"id", "title", "updated_at"}),
			processDrainSnapshot(t, db, "task_completion_locks", []string{"task_id", "locker_id", "queue_id", "lease_generation", "lease_root"}),
			processDrainSnapshot(t, db, "dispatch_lifecycle_receipts", []string{"effect_id", "command_digest", "applied_generation", "binding", "receipt"}),
		}
	}
	before := history(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upgraded.Close() })
	var version int
	if err := upgraded.db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion || RegisteredSchemaVersion() != version {
		t.Errorf("upgrade schema version=%d registered=%d err=%v, want %d", version, RegisteredSchemaVersion(), err, SchemaVersion)
	}
	if !reflect.DeepEqual(history(upgraded.db), before) {
		t.Error("migration changed historical rows")
	}
	fresh := newTestStore(t)
	for _, name := range []string{"dispatch_pool_adoptions", "dispatch_pool_receipts", "dispatch_pool_adopted_task", "dispatch_pool_task_delete_guard"} {
		var upgradeDDL, freshDDL string
		query := "SELECT sql FROM sqlite_schema WHERE name=?"
		if err := upgraded.db.QueryRow(query, name).Scan(&upgradeDDL); err != nil {
			t.Errorf("upgraded %s: %v", name, err)
			continue
		}
		if err := fresh.db.QueryRow(query, name).Scan(&freshDDL); err != nil || upgradeDDL != freshDDL {
			t.Errorf("fresh %s differs from upgrade: %v", name, err)
		}
	}
	for _, effect := range []string{"missing", "effect"} {
		ref := daemonproto.DispatchLifecycleReceipt{EffectID: effect, CommandDigest: "digest", RequestDigest: "req",
			Binding: daemonproto.DispatchLifecycleBinding{TaskID: "task", RunID: "run"}}
		conn, err := upgraded.db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		err = insertPoolAdoption(t.Context(), conn, "missing", ref)
		if closeErr := conn.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		var refusal *PoolRefusalError
		if !errors.As(err, &refusal) || refusal.Code != coord.OwnershipConflict {
			t.Errorf("acceptance %q: want ownership refusal, got %v", effect, err)
		}
	}

	var columns int
	if err := upgraded.db.QueryRow("SELECT count(*) FROM pragma_table_info('task_completion_locks')").Scan(&columns); err != nil || columns != 5 {
		t.Errorf("legacy lock column count = %d: %v", columns, err)
	}
	if _, err := upgraded.db.Exec("INSERT INTO dispatch_pool_adoptions(row_key,task_id,run_id,acceptance_effect_id,phase,lock_operation_id) VALUES('row','task','run','effect','closed','lock')"); err == nil {
		t.Error("closed adoption with lock ownership accepted")
	}
	insert := `INSERT INTO dispatch_pool_receipts(operation_id,row_key,generation,slot,kind,request_digest,disposition,receipt,undo)
        VALUES(?,'row',?,?,?,?,'applied','{}',?)`
	digest := strings.Repeat("a", 64)
	if _, err := upgraded.db.Exec(insert, "lock", 1, "lock", "lock", digest, "{}"); err != nil {
		t.Fatalf("valid receipt insert: %v", err)
	}
	for _, args := range [][]any{
		{"duplicate", 1, "lock", "lock", digest, nil},
		{"generation", 0, "lock", "lock", digest, nil},
		{"slot", 1, "complete", "complete", digest, nil},
		{"digest", 1, "ack", "ack", strings.Repeat("z", 64), nil},
		{"undo", 1, "ack", "ack", digest, "{}"},
	} {
		if _, err := upgraded.db.Exec(insert, args...); err == nil {
			t.Errorf("invalid %s receipt accepted", args[0])
		}
	}
}
