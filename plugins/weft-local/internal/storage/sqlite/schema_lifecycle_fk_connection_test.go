package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// The lifecycle-constraint rebuild drops and recreates tasks, which child
// tables reference with ON DELETE CASCADE. It must run on the connection where
// foreign keys are off. Every connection now opens with foreign_keys=ON, so a
// rebuild whose transaction lands on a different pooled connection than the
// one that turned foreign keys off would cascade-delete those children.
// SetMaxIdleConns(0) makes the pool close each released connection, so any
// statement not pinned to one connection gets a fresh foreign_keys=ON one.
func TestLifecycleRebuildRunsWhereForeignKeysAreOff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "fk"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "a"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: a.ID, DependsOnTaskID: b.ID}); err != nil {
		t.Fatal(err)
	}

	// Force the rebuild: recreate tasks without its in_progress CHECK, keeping
	// every row, on one pinned connection with foreign keys off.
	var liveDDL string
	if err := s.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='tasks'`).Scan(&liveDDL); err != nil {
		t.Fatal(err)
	}
	forcedDDL := dropDDLLine(t, liveDDL, "CHECK(status != 'in_progress'")
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`PRAGMA foreign_keys=OFF`,
		`CREATE TABLE _fixture_tasks AS SELECT * FROM tasks`,
		`DROP TABLE tasks`,
		forcedDDL,
		`INSERT INTO tasks SELECT * FROM _fixture_tasks`,
		`DROP TABLE _fixture_tasks`,
		`PRAGMA foreign_keys=ON`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("fixture %q: %v", stmt, err)
		}
	}
	_ = conn.Close()
	if got := countRows(t, s, "task_dependencies"); got != 1 {
		t.Fatalf("fixture lost its dependency row: %d", got)
	}

	s.db.SetMaxIdleConns(0)
	if err := s.migrateTasksLifecycleConstraints(t.Context()); err != nil {
		t.Fatalf("migrateTasksLifecycleConstraints: %v", err)
	}
	if got := countRows(t, s, "task_dependencies"); got != 1 {
		t.Fatalf("the lifecycle rebuild cascade-deleted task_dependencies (%d rows left): it ran on a connection with foreign keys on", got)
	}
	var fk int
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign keys after the rebuild = %d (%v), want 1", fk, err)
	}
}

func countRows(t *testing.T, s *SQLiteStore, table string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
