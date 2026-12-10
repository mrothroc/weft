package sqlite

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// seedProjectsWithStatuses creates one project per (name, status) pair and
// returns the store. Status must be one of the schema-allowed values
// ('active', 'archived').
func seedProjectsWithStatuses(t *testing.T, store *SQLiteStore, byName map[string]string) {
	t.Helper()
	ctx := context.Background()
	for name, status := range byName {
		created, err := store.CreateProject(ctx, model.CreateProject{Name: name})
		if err != nil {
			t.Fatalf("CreateProject(%q): %v", name, err)
		}
		if status != "" && status != created.Status {
			s := status
			if _, err := store.UpdateProject(ctx, created.ID, model.UpdateProject{Status: &s}); err != nil {
				t.Fatalf("UpdateProject(%q -> %q): %v", name, status, err)
			}
		}
	}
}

func projectNames(projects []model.Project) []string {
	names := make([]string, 0, len(projects))
	for i := range projects {
		names = append(names, projects[i].Name)
	}
	sort.Strings(names)
	return names
}

// TestListProjectsSingleStatus pins the back-compat single-status (eq) filter
// path: only the project whose status equals filter.Status is returned.
func TestListProjectsSingleStatus(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	seedProjectsWithStatuses(t, store, map[string]string{
		"alpha-active":  "active",
		"beta-archived": "archived",
		"gamma-active":  "active",
	})

	got, err := store.ListProjects(ctx, storage.ProjectFilter{Status: "archived"})
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	names := projectNames(got)
	if len(names) != 1 || names[0] != "beta-archived" {
		t.Errorf("single-status filter returned %v, want [beta-archived]", names)
	}
}

// TestListProjectsMultiStatus pins the multi-status (IN) filter path: every
// project whose status is one of filter.Statuses is returned, and statuses
// outside the set are excluded.
func TestListProjectsMultiStatus(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	seedProjectsWithStatuses(t, store, map[string]string{
		"alpha-active":  "active",
		"beta-archived": "archived",
		"gamma-active":  "active",
	})

	got, err := store.ListProjects(ctx, storage.ProjectFilter{
		Statuses: []string{"active", "archived"},
	})
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	names := projectNames(got)
	want := []string{"alpha-active", "beta-archived", "gamma-active"}
	if len(names) != len(want) {
		t.Fatalf("multi-status filter returned %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("multi-status filter returned %v, want %v", names, want)
			break
		}
	}

	// A narrower multi-status set excludes non-matching statuses.
	gotActive, err := store.ListProjects(ctx, storage.ProjectFilter{
		Statuses: []string{"active"},
	})
	if err != nil {
		t.Fatalf("ListProjects (active only): %v", err)
	}
	activeNames := projectNames(gotActive)
	wantActive := []string{"alpha-active", "gamma-active"}
	if len(activeNames) != len(wantActive) || activeNames[0] != wantActive[0] || activeNames[1] != wantActive[1] {
		t.Errorf("single-element multi-status filter returned %v, want %v", activeNames, wantActive)
	}
}

// TestListProjectsEmptyStatusesReturnsAll pins the empty-skip contract: an
// empty Statuses slice applies no status filter (parity with empty Status).
func TestListProjectsEmptyStatusesReturnsAll(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	seedProjectsWithStatuses(t, store, map[string]string{
		"alpha-active":  "active",
		"beta-archived": "archived",
	})

	got, err := store.ListProjects(ctx, storage.ProjectFilter{Statuses: nil})
	if err != nil {
		t.Fatalf("ListProjects: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("empty Statuses returned %d projects, want 2 (no filter)", len(got))
	}
}

// newProjectStoreForTest mirrors newTaskStoreForTest but is scoped to the
// projects_test.go file to keep test helpers per-domain.
func newProjectStoreForTest(t *testing.T) *SQLiteStore {
	t.Helper()
	dir := t.TempDir()
	store, err := New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestCreateProjectProcessNameRoundtrip is a regression test for the
// silent-data-loss bug where `process_name` was accepted at the create
// boundary but dropped by the plugin SELECT/INSERT/scan path (plugin
// model.Project had no ProcessName field; plugin projects table had no
// process_name column; scanProject didn't scan it). The fix wires
// process_name end-to-end so create→get returns the supplied value.
//
// Without this round-trip pinned, sharedtasks.localProcess.resolve would
// silently fall back to the global-default process for every project,
// breaking per-project custom workflows.
func TestCreateProjectProcessNameRoundtrip(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	created, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "ProcessName Alpha",
		ProcessName: "simple-pipeline",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if created.ProcessName != "simple-pipeline" {
		t.Errorf("created.ProcessName = %q, want %q", created.ProcessName, "simple-pipeline")
	}

	got, err := store.GetProject(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.ProcessName != "simple-pipeline" {
		t.Errorf("get.ProcessName = %q, want %q", got.ProcessName, "simple-pipeline")
	}
}

// TestCreateProjectProcessNameDefaultsToEmpty asserts the storage default
// surfaces when ProcessName is omitted. Empty string is the resolver's
// sentinel for "use global default process".
func TestCreateProjectProcessNameDefaultsToEmpty(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	created, err := store.CreateProject(ctx, model.CreateProject{
		Name: "Default ProcessName",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if created.ProcessName != "" {
		t.Errorf("created.ProcessName = %q, want empty string (resolver fallback sentinel)", created.ProcessName)
	}

	got, err := store.GetProject(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.ProcessName != "" {
		t.Errorf("get.ProcessName = %q, want empty string", got.ProcessName)
	}
}

// TestUpdateProjectProcessNameRoundtrip is a regression test for the
// related bug where the update path did not expose ProcessName at all
// (plugin model.UpdateProject had no ProcessName field; the UPDATE SQL
// did not bind process_name; the adapter didn't extract it). The fix
// wires update→get so a ProcessName change persists.
func TestUpdateProjectProcessNameRoundtrip(t *testing.T) {
	store := newProjectStoreForTest(t)
	ctx := context.Background()

	created, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "Update Target",
		ProcessName: "alpha",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	newProc := "beta"
	updated, err := store.UpdateProject(ctx, created.ID, model.UpdateProject{
		ProcessName: &newProc,
	})
	if err != nil {
		t.Fatalf("UpdateProject: %v", err)
	}
	if updated.ProcessName != "beta" {
		t.Errorf("updated.ProcessName = %q, want %q", updated.ProcessName, "beta")
	}

	got, err := store.GetProject(ctx, created.ID)
	if err != nil {
		t.Fatalf("GetProject: %v", err)
	}
	if got.ProcessName != "beta" {
		t.Errorf("get.ProcessName = %q, want %q", got.ProcessName, "beta")
	}
}

// TestMigration_ProcessNameAddsColumnOnDowngrade simulates a pre-process_name
// DB by table-rebuilding projects without the process_name column and
// stamping the schema version back to BEFORE the migration that introduces
// process_name, then re-opens and asserts the migration adds the column back
// and bumps the schema version to the current value.
//
// process_name is added by the v35->v36 migration specifically, so the
// downgrade target is pinned to 35 (the source version of that step) rather
// than a floating SchemaVersion-1 — otherwise a later version bump (whose
// migration does not touch process_name) would stamp at current-1 and the
// process_name step would never re-run.
func TestMigration_ProcessNameAddsColumnOnDowngrade(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")

	const priorVersion = 35 // source version of the v35->v36 process_name migration

	// Step 1: open fresh (has process_name) and seed a project.
	s1, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New (fresh): %v", err)
	}
	if _, err := s1.CreateProject(context.Background(), model.CreateProject{
		Name:        "Pre-downgrade project",
		ProcessName: "simple-pipeline",
	}); err != nil {
		t.Fatalf("CreateProject pre-downgrade: %v", err)
	}

	// Step 2: rebuild projects table WITHOUT process_name, stamp version back.
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=OFF: %v", err)
	}
	if _, err := s1.db.Exec(`CREATE TABLE projects_old (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		description TEXT NOT NULL DEFAULT '',
		status      TEXT NOT NULL DEFAULT 'active' CHECK(status IN ('active','archived')),
		priority    TEXT NOT NULL DEFAULT 'medium'
		            CHECK(priority IN ('critical','high','medium','low')),
		created_at  TEXT NOT NULL,
		updated_at  TEXT NOT NULL
	)`); err != nil {
		t.Fatalf("create projects_old: %v", err)
	}
	if _, err := s1.db.Exec(`INSERT INTO projects_old (id, name, description, status, priority, created_at, updated_at)
		SELECT id, name, description, status, priority, created_at, updated_at FROM projects`); err != nil {
		t.Fatalf("copy into projects_old: %v", err)
	}
	if _, err := s1.db.Exec(`DROP TABLE projects`); err != nil {
		t.Fatalf("drop projects: %v", err)
	}
	if _, err := s1.db.Exec(`ALTER TABLE projects_old RENAME TO projects`); err != nil {
		t.Fatalf("rename projects_old: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, s1.db)
	if _, err := s1.db.Exec(`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`,
		strconv.Itoa(priorVersion)); err != nil {
		t.Fatalf("stamp prior version: %v", err)
	}
	if _, err := s1.db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatalf("PRAGMA foreign_keys=ON: %v", err)
	}
	_ = s1.Close()

	// Step 3: re-open. Migration should add process_name back and bump version.
	s2, err := New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("New (post-migration): %v", err)
	}
	defer func() { _ = s2.Close() }()

	// Verify schema version bumped back to current.
	var version string
	if err := s2.db.QueryRow(`SELECT value FROM _weft_meta WHERE key = 'schema_version'`).Scan(&version); err != nil {
		t.Fatalf("read schema_version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version = %q, want %d", version, SchemaVersion)
	}

	// Verify process_name column exists.
	rows, err := s2.db.Query(`PRAGMA table_info(projects)`)
	if err != nil {
		t.Fatalf("PRAGMA table_info(projects): %v", err)
	}
	defer func() { _ = rows.Close() }()
	var hasCol bool
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt any
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			t.Fatalf("scan PRAGMA: %v", err)
		}
		if name == "process_name" {
			hasCol = true
		}
	}
	if !hasCol {
		t.Error("process_name column missing after migration")
	}

	// Verify the pre-downgrade project survived (with default empty
	// process_name — original value cannot be recovered because the
	// column was destroyed by the simulated downgrade).
	var count int
	if err := s2.db.QueryRow(`SELECT COUNT(*) FROM projects WHERE name = 'Pre-downgrade project'`).Scan(&count); err != nil {
		t.Fatalf("count surviving project: %v", err)
	}
	if count != 1 {
		t.Errorf("surviving project count = %d, want 1", count)
	}
}
