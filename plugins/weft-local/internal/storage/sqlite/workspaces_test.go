package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestWorkspaceStorage(t *testing.T) {
	ctx := context.Background()
	s, err := New(filepath.Join(t.TempDir(), "sdlc.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	w, err := s.CreateWorkspace(ctx, model.CreateWorkspace{Name: "main", Description: "description"})
	if err != nil {
		t.Fatal(err)
	}
	if w.ID == "" || w.CreatedAt.IsZero() || w.Name != "main" || w.Description != "description" {
		t.Fatalf("%+v", w)
	}
	if _, err = s.CreateWorkspace(ctx, model.CreateWorkspace{Name: "main"}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err = s.CreateWorkspace(ctx, model.CreateWorkspace{}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}
	for _, name := range []string{" main", "main ", "main\t"} {
		if _, err := s.CreateWorkspace(ctx, model.CreateWorkspace{Name: name}); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("noncanonical name %q: %v", name, err)
		}
	}
	if _, err = s.AssignWorkspace(ctx, "main", "missing"); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("missing project: %v", err)
	}
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.AssignWorkspace(ctx, "main", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.AssignWorkspace(ctx, "main", p.ID)
	if err != nil || a.ID != b.ID {
		t.Fatalf("duplicate assignment: %v %+v %+v", err, a, b)
	}
	if a.WorkspaceID != w.ID || a.WorkspaceName != "main" || a.ProjectID != p.ID {
		t.Fatalf("%+v", a)
	}
	rows, err := s.ListWorkspaceAssignments(ctx, "main")
	if err != nil || len(rows) != 1 {
		t.Fatalf("%v %v", rows, err)
	}
	if err = s.WithTx(ctx, func(tx storage.Store) error {
		ws := tx.(storage.WorkspaceStore)
		return ws.UnassignWorkspace(ctx, "main", p.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.UnassignWorkspace(ctx, "main", p.ID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListWorkspaceAssignments(ctx, "main")
	if err != nil || len(rows) != 0 {
		t.Fatalf("%v %v", rows, err)
	}
	ws, err := s.ListWorkspaces(ctx)
	if err != nil || len(ws) != 1 {
		t.Fatalf("%v %v", ws, err)
	}
}

func TestWorkspaceMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sdlc.db")
	ddl, err := os.ReadFile("testdata/workspaces_v45.sql")
	if err != nil {
		t.Fatal(err)
	}
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec(string(ddl)); err != nil {
		t.Fatal(err)
	}
	if _, err = old.Exec("INSERT INTO projects(id,name,created_at,updated_at) VALUES ('preserved','preserved','2026-01-01T00:00:00.000000000Z','2026-01-01T00:00:00.000000000Z')"); err != nil {
		t.Fatal(err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err = s.GetProject(ctx, "preserved"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateWorkspace(ctx, model.CreateWorkspace{Name: "migrated"}); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err = migrateV45ToV46(tx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetWorkspaceByName(ctx, "migrated"); err != nil {
		t.Fatal(err)
	}
}

func TestAssignWorkspaceScanErrorReturnsNil(t *testing.T) {
	ctx := context.Background()
	s, err := New(filepath.Join(t.TempDir(), "sdlc.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := s.CreateWorkspace(ctx, model.CreateWorkspace{Name: "main"}); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.AssignWorkspace(ctx, "main", p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE workspace_assignments SET created_at = ? WHERE id = ?", "invalid-timestamp", a.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.AssignWorkspace(ctx, "main", p.ID)
	var parseErr *time.ParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("expected persisted timestamp scan error, got %v", err)
	}
	if got != nil {
		t.Fatalf("assignment returned alongside scan error: %+v, %v", got, err)
	}
}
