package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const projectSelectByID = "SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects WHERE id = ?"

func TestPluralize(t *testing.T) {
	tests := []struct {
		singular string
		want     string
	}{
		// regular nouns (current labels() callers)
		{"task", "tasks"},
		{"epic", "epics"},
		{"design", "designs"},
		{"decision", "decisions"},
		{"release", "releases"},
		{"project", "projects"},
		{"relationship", "relationships"},
		// vowel + y keeps the naive "+s"
		{"journey", "journeys"},
		{"day", "days"},
		// consonant + y becomes "ies"
		{"category", "categories"},
		{"dependency", "dependencies"},
		// sibilant endings take "es"
		{"status", "statuses"},
		{"box", "boxes"},
		{"batch", "batches"},
		{"dish", "dishes"},
		// empty is safe
		{"", ""},
	}
	for _, tc := range tests {
		if got := pluralize(tc.singular); got != tc.want {
			t.Errorf("pluralize(%q) = %q, want %q", tc.singular, got, tc.want)
		}
	}
}

func TestLabelsUsesRobustPlural(t *testing.T) {
	if got := labels("journey"); got != (listLabels{"journey", "journeys"}) {
		t.Errorf("labels(journey) = %#v, want {journey journeys}", got)
	}
	if got := labels("category"); got != (listLabels{"category", "categories"}) {
		t.Errorf("labels(category) = %#v, want {category categories}", got)
	}
}

func TestGetByIDProject(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	created, err := createProject(ctx, store.db, model.CreateProject{Name: "alpha"})
	if err != nil {
		t.Fatalf("createProject: %v", err)
	}

	got, err := getByID(ctx, store.db, projectSelectByID, created.ID, "project", scanProject)
	if err != nil {
		t.Fatalf("getByID: %v", err)
	}
	if got.ID != created.ID || got.Name != "alpha" {
		t.Fatalf("getByID returned %#v, want ID %q and name alpha", got, created.ID)
	}

	missing, err := getByID(ctx, store.db, projectSelectByID, "missing", "project", scanProject)
	if err == nil {
		t.Fatal("getByID missing: got nil error")
	}
	if missing != nil {
		t.Fatalf("getByID missing returned %#v, want nil", missing)
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("getByID missing error = %v, want ErrNotFound", err)
	}
	if got, want := err.Error(), "project missing: not found"; got != want {
		t.Fatalf("getByID missing error = %q, want %q", got, want)
	}
}

func TestFinishListProjectOrderLimitOffsetAndEmpty(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	insertProjectRow(t, ctx, store, "p1", "one", time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p2", "two", time.Date(2026, 1, 1, 0, 0, 2, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p3", "three", time.Date(2026, 1, 1, 0, 0, 2, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p4", "four", time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC))

	got, err := finishList(ctx, store.db,
		"SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects",
		nil, nil, 2, 1, "project", scanProject,
	)
	if err != nil {
		t.Fatalf("finishList: %v", err)
	}
	if len(got) != 2 || got[0].ID != "p3" || got[1].ID != "p2" {
		t.Fatalf("finishList order/limit/offset returned IDs %v, want [p3 p2]", projectIDs(got))
	}

	empty, err := finishList(ctx, store.db,
		"SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects",
		[]string{"status = ?"}, []any{"archived"}, 0, 0, "project", scanProject,
	)
	if err != nil {
		t.Fatalf("finishList empty: %v", err)
	}
	if empty == nil {
		t.Fatal("finishList empty returned nil slice, want non-nil")
	}
	if len(empty) != 0 {
		t.Fatalf("finishList empty returned %d rows, want 0", len(empty))
	}
}

func TestFinishListProjectOffsetOnly(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	insertProjectRow(t, ctx, store, "p1", "one", time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p2", "two", time.Date(2026, 1, 1, 0, 0, 2, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p3", "three", time.Date(2026, 1, 1, 0, 0, 3, 0, time.UTC))
	insertProjectRow(t, ctx, store, "p4", "four", time.Date(2026, 1, 1, 0, 0, 4, 0, time.UTC))

	got, err := finishList(ctx, store.db,
		"SELECT id, name, description, status, priority, process_name, created_at, updated_at FROM projects",
		nil, nil, 0, 2, "project", scanProject,
	)
	if err != nil {
		t.Fatalf("finishList offset-only: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("finishList offset-only returned %d rows, want 2", len(got))
	}
	if got[0].ID != "p2" || got[1].ID != "p1" {
		t.Fatalf("finishList offset-only returned IDs %v, want [p2 p1]", projectIDs(got))
	}
}

func TestDeleteByIDProjectNotFound(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	err := deleteByID(ctx, store.db, "projects", "absent", "project")
	if err == nil {
		t.Fatal("deleteByID missing: got nil error")
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("deleteByID missing error = %v, want ErrNotFound", err)
	}
	if got, want := err.Error(), "project absent: not found"; got != want {
		t.Fatalf("deleteByID missing error = %q, want %q", got, want)
	}
}

func TestCreateExported(t *testing.T) {
	sentinel := errors.New("boom")
	rec := &recordingExporter{}

	created, err := createExported(rec, "projects", func(v *fakeEntity) string { return v.ID }, func() (*fakeEntity, error) {
		return &fakeEntity{ID: "p1"}, nil
	})
	if err != nil {
		t.Fatalf("createExported success: %v", err)
	}
	if created.ID != "p1" {
		t.Fatalf("createExported returned %#v, want ID p1", created)
	}
	if len(rec.exports) != 1 || rec.exports[0].entityType != "projects" || rec.exports[0].id != "p1" || rec.exports[0].value != created {
		t.Fatalf("exports = %#v, want one projects/p1 export", rec.exports)
	}

	_, err = createExported(rec, "projects", func(v *fakeEntity) string { return v.ID }, func() (*fakeEntity, error) {
		return nil, sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("createExported error = %v, want sentinel", err)
	}
	if len(rec.exports) != 1 {
		t.Fatalf("createExported error fired export; exports = %#v", rec.exports)
	}
}

func TestDeleteExported(t *testing.T) {
	sentinel := errors.New("boom")
	rec := &recordingExporter{}

	if err := deleteExported(rec, "projects", "p1", func() error { return nil }); err != nil {
		t.Fatalf("deleteExported success: %v", err)
	}
	if len(rec.removes) != 1 || rec.removes[0].entityType != "projects" || rec.removes[0].id != "p1" {
		t.Fatalf("removes = %#v, want one projects/p1 removal", rec.removes)
	}

	err := deleteExported(rec, "projects", "p2", func() error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("deleteExported error = %v, want sentinel", err)
	}
	if len(rec.removes) != 1 {
		t.Fatalf("deleteExported error fired removal; removes = %#v", rec.removes)
	}
}

func insertProjectRow(t *testing.T, ctx context.Context, store *SQLiteStore, id, name string, createdAt time.Time) {
	t.Helper()
	ts := formatTime(createdAt)
	_, err := store.db.ExecContext(ctx,
		`INSERT INTO projects (id, name, description, status, priority, process_name, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, name, "", "active", "medium", "", ts, ts,
	)
	if err != nil {
		t.Fatalf("insert project %s: %v", id, err)
	}
}

func projectIDs(projects []model.Project) []string {
	ids := make([]string, 0, len(projects))
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	return ids
}

type fakeEntity struct {
	ID string
}

type exportCall struct {
	entityType string
	id         string
	value      any
}

type removeCall struct {
	entityType string
	id         string
}

type recordingExporter struct {
	exports []exportCall
	removes []removeCall
}

func (r *recordingExporter) maybeExport(entityType, id string, v any) {
	r.exports = append(r.exports, exportCall{entityType: entityType, id: id, value: v})
}

func (r *recordingExporter) maybeRemoveExport(entityType, id string) {
	r.removes = append(r.removes, removeCall{entityType: entityType, id: id})
}

var _ storage.Store = (*SQLiteStore)(nil)
