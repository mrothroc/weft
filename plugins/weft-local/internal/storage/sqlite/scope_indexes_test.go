package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestScopeIndexesFreshAndUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scope.db")
	s, err := New(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "preserved"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		t.Helper()
		for _, table := range []string{"tasks", "epics", "releases", "decisions"} {
			rows, err := s.db.Query("EXPLAIN QUERY PLAN SELECT id FROM "+table+" WHERE project_id=?", project.ID)
			if err != nil {
				t.Fatal(err)
			}
			var details []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				details = append(details, detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if err := rows.Close(); err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(details, ";")
			t.Log(table + ": " + plan)
			if !strings.Contains(plan, "SEARCH "+table+" USING") {
				t.Errorf("scope filter requires an index: %s", plan)
			}
		}
	}
	t.Run("fresh", check)
	// Index-only upgrade: reproduce the previous index set without changing rows.
	removeAttestationCutoverForHistoricalFixture(t, s.db)
	for _, q := range []string{"DROP INDEX IF EXISTS idx_tasks_project_id", "DROP INDEX IF EXISTS idx_epics_project_id", "UPDATE _weft_meta SET value='46' WHERE key='schema_version'"} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("upgrade", check)
	if _, err := s.GetProject(t.Context(), project.ID); err != nil {
		t.Fatal("upgrade lost project", err)
	}
	version, err := s.readStoredSchemaVersion()
	// Assert the CURRENT schema version rather than a literal: a version bump
	// must not leave this upgrade test pinned to a stale number.
	if err != nil || version != SchemaVersion {
		t.Fatalf("version=%d err=%v want=%d", version, err, SchemaVersion)
	}
}
