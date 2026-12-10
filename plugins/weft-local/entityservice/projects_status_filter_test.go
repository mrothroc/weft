package entityservice

import (
	"context"
	"sort"
	"testing"

	"wefthq.dev/weft/core/entity"
)

// seedProjectWithStatus creates a project via the provider and, when status is
// non-empty and differs from the create-time default, updates it to status.
// It returns the project ID.
func seedProjectWithStatus(t *testing.T, ctx context.Context, p *Provider, name, status string) string {
	t.Helper()
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindProject,
		Data: map[string]any{"name": name},
	})
	if err != nil {
		t.Fatalf("create project %q: %v", name, err)
	}
	if status != "" && string(rec.Lifecycle) != status {
		if _, err := p.Update(ctx, entity.UpdateOp{
			Ref:  rec.Ref,
			Data: map[string]any{"status": status},
		}); err != nil {
			t.Fatalf("update project %q -> %q: %v", name, status, err)
		}
	}
	return rec.Ref.ID
}

func listedProjectNames(t *testing.T, records []entity.Record) []string {
	t.Helper()
	names := make([]string, 0, len(records))
	for _, r := range records {
		n, _ := r.Data["name"].(string)
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TestProjectsList_SingleStatus pins the back-compat single-status (eq) filter
// at the entity-service handler boundary: a bare status value selects only the
// matching project.
func TestProjectsList_SingleStatus(t *testing.T) {
	p, _ := newTestProviderFull(t)
	ctx := context.Background()

	seedProjectWithStatus(t, ctx, p, "alpha-active", "active")
	seedProjectWithStatus(t, ctx, p, "beta-archived", "archived")
	seedProjectWithStatus(t, ctx, p, "gamma-active", "active")

	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "status", Op: entity.OpEqual, Value: "archived"},
		}},
	})
	if err != nil {
		t.Fatalf("list (single status): %v", err)
	}
	names := listedProjectNames(t, rows)
	if len(names) != 1 || names[0] != "beta-archived" {
		t.Errorf("single-status filter returned %v, want [beta-archived]", names)
	}
}

// TestProjectsList_MultiStatusCSV pins the multi-status path: a comma-separated
// status value selects every project whose status is one of the listed values.
func TestProjectsList_MultiStatusCSV(t *testing.T) {
	p, _ := newTestProviderFull(t)
	ctx := context.Background()

	seedProjectWithStatus(t, ctx, p, "alpha-active", "active")
	seedProjectWithStatus(t, ctx, p, "beta-archived", "archived")
	seedProjectWithStatus(t, ctx, p, "gamma-active", "active")

	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "status", Op: entity.OpEqual, Value: "active,archived"},
		}},
	})
	if err != nil {
		t.Fatalf("list (multi status): %v", err)
	}
	names := listedProjectNames(t, rows)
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
}

// TestProjectsList_MultiStatusCSVWhitespaceAndEmpties pins the empty-skip /
// trim contract on the comma-separated input: surrounding whitespace is
// trimmed and empty segments are dropped, so "active, , archived," behaves the
// same as "active,archived".
func TestProjectsList_MultiStatusCSVWhitespaceAndEmpties(t *testing.T) {
	p, _ := newTestProviderFull(t)
	ctx := context.Background()

	seedProjectWithStatus(t, ctx, p, "alpha-active", "active")
	seedProjectWithStatus(t, ctx, p, "beta-archived", "archived")

	rows, err := p.List(ctx, entity.ListOp{
		Kind: KindProject,
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{
			{Field: "status", Op: entity.OpEqual, Value: "active, , archived,"},
		}},
	})
	if err != nil {
		t.Fatalf("list (multi status w/ whitespace): %v", err)
	}
	names := listedProjectNames(t, rows)
	want := []string{"alpha-active", "beta-archived"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] {
		t.Errorf("whitespace/empty multi-status filter returned %v, want %v", names, want)
	}
}

// TestProjectsList_EmptyStatusReturnsAll pins that a missing/empty status
// filter applies no status constraint.
func TestProjectsList_EmptyStatusReturnsAll(t *testing.T) {
	p, _ := newTestProviderFull(t)
	ctx := context.Background()

	seedProjectWithStatus(t, ctx, p, "alpha-active", "active")
	seedProjectWithStatus(t, ctx, p, "beta-archived", "archived")

	rows, err := p.List(ctx, entity.ListOp{Kind: KindProject})
	if err != nil {
		t.Fatalf("list (no filter): %v", err)
	}
	if len(rows) != 2 {
		t.Errorf("no-status-filter returned %d projects, want 2", len(rows))
	}
}
