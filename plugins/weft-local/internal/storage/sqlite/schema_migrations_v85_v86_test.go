package sqlite

import (
	"path/filepath"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestDesignHistoryUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "sdlc.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	// Frozen from schema.go at 5c86cb57.
	_, err = s.db.Exec(`DROP TABLE designs;
 CREATE TABLE designs (
    id          TEXT PRIMARY KEY,
    task_id     TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    content     TEXT NOT NULL,
    author      TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL DEFAULT 'draft'
                CHECK(status IN ('draft','approved','rejected')),
    reviewed_at TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL
 );
 UPDATE _weft_meta SET value='85' WHERE key='schema_version';`)
	if err != nil {
		t.Fatal(err)
	}
	cols := pragmaTableColumns(t, s.db, "designs")
	seedSentinelRow(t, s.db, "designs", tableSentinelSpec{overrides: map[string]string{"task_id": task.ID, "status": "approved"}})
	before := selectColumnValues(t, s.db, "designs", cols)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upgraded.Close() }()
	assertEveryColumnPreserved(t, "design upgrade", upgraded.db, "designs", cols, before)
	var retired int
	if err := upgraded.db.QueryRow("SELECT retired FROM designs").Scan(&retired); err != nil || retired != 0 {
		t.Fatal(retired, err)
	}
}
