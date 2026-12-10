package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestEntityUpdate_ExpectedUpdatedAt pins end-to-end optimistic-concurrency-
// control for the four entity update paths (release, project, epic, journey)
// that previously accepted an if_match_version token at the adapter boundary
// but never threaded it into the storage WHERE predicate. The contract mirrors
// the task/design OCC tests:
//   - stale ExpectedUpdatedAt -> ErrConflict
//   - matching ExpectedUpdatedAt -> success + advances updated_at
//   - nil ExpectedUpdatedAt -> backward-compatible current-row OCC
//
// Each case provides a seed (returning id + current updated_at) and an update
// closure parameterized by the name to set and an optional ExpectedUpdatedAt;
// it returns the resulting updated_at so the shared assertions can run.
//
// nolint:dupl // The per-entity case structs share a parent-then-child seed
// shape but bind distinct Create/Update store methods per entity; collapsing
// them further would hide which entity's storage path is under test.
func TestEntityUpdate_ExpectedUpdatedAt(t *testing.T) {
	type updated struct {
		updatedAt time.Time
	}
	cases := []struct {
		name string
		// seed creates the entity (and any parents) and returns (id, updatedAt).
		seed func(t *testing.T, ctx context.Context, store *SQLiteStore) (string, time.Time)
		// update applies a name change with an optional ExpectedUpdatedAt token.
		update func(ctx context.Context, store *SQLiteStore, id, name string, expected *time.Time) (updated, error)
	}{
		{
			name: "release",
			seed: func(t *testing.T, ctx context.Context, store *SQLiteStore) (string, time.Time) {
				project, err := store.CreateProject(ctx, model.CreateProject{Name: "Release OCC Project"})
				if err != nil {
					t.Fatalf("CreateProject: %v", err)
				}
				rel, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "v1"})
				if err != nil {
					t.Fatalf("CreateRelease: %v", err)
				}
				return rel.ID, rel.UpdatedAt
			},
			update: func(ctx context.Context, store *SQLiteStore, id, name string, expected *time.Time) (updated, error) {
				r, err := store.UpdateRelease(ctx, id, model.UpdateRelease{Name: &name, ExpectedUpdatedAt: expected})
				if err != nil {
					return updated{}, err
				}
				return updated{updatedAt: r.UpdatedAt}, nil
			},
		},
		{
			name: "project",
			seed: func(t *testing.T, ctx context.Context, store *SQLiteStore) (string, time.Time) {
				p, err := store.CreateProject(ctx, model.CreateProject{Name: "Project OCC"})
				if err != nil {
					t.Fatalf("CreateProject: %v", err)
				}
				return p.ID, p.UpdatedAt
			},
			update: func(ctx context.Context, store *SQLiteStore, id, name string, expected *time.Time) (updated, error) {
				p, err := store.UpdateProject(ctx, id, model.UpdateProject{Name: &name, ExpectedUpdatedAt: expected})
				if err != nil {
					return updated{}, err
				}
				return updated{updatedAt: p.UpdatedAt}, nil
			},
		},
		{
			name: "epic",
			seed: func(t *testing.T, ctx context.Context, store *SQLiteStore) (string, time.Time) {
				project, err := store.CreateProject(ctx, model.CreateProject{Name: "Epic OCC Project"})
				if err != nil {
					t.Fatalf("CreateProject: %v", err)
				}
				e, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: project.ID, Name: "Epic OCC"})
				if err != nil {
					t.Fatalf("CreateEpic: %v", err)
				}
				return e.ID, e.UpdatedAt
			},
			update: func(ctx context.Context, store *SQLiteStore, id, name string, expected *time.Time) (updated, error) {
				e, err := store.UpdateEpic(ctx, id, model.UpdateEpic{Name: &name, ExpectedUpdatedAt: expected})
				if err != nil {
					return updated{}, err
				}
				return updated{updatedAt: e.UpdatedAt}, nil
			},
		},
		{
			name: "journey",
			seed: func(t *testing.T, ctx context.Context, store *SQLiteStore) (string, time.Time) {
				project, err := store.CreateProject(ctx, model.CreateProject{Name: "Journey OCC Project"})
				if err != nil {
					t.Fatalf("CreateProject: %v", err)
				}
				epic, err := store.CreateEpic(ctx, model.CreateEpic{ProjectID: project.ID, Name: "Journey OCC Epic"})
				if err != nil {
					t.Fatalf("CreateEpic: %v", err)
				}
				j, err := store.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "Journey OCC"})
				if err != nil {
					t.Fatalf("CreateJourney: %v", err)
				}
				return j.ID, j.UpdatedAt
			},
			update: func(ctx context.Context, store *SQLiteStore, id, name string, expected *time.Time) (updated, error) {
				j, err := store.UpdateJourney(ctx, id, model.UpdateJourney{Name: &name, ExpectedUpdatedAt: expected})
				if err != nil {
					return updated{}, err
				}
				return updated{updatedAt: j.UpdatedAt}, nil
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("stale ExpectedUpdatedAt returns ErrConflict", func(t *testing.T) {
				store := newProjectStoreForTest(t)
				ctx := context.Background()
				id, stale := tc.seed(t, ctx, store)

				if _, err := tc.update(ctx, store, id, "first", nil); err != nil {
					t.Fatalf("first update: %v", err)
				}
				_, err := tc.update(ctx, store, id, "second", &stale)
				if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("stale ExpectedUpdatedAt error = %v, want ErrConflict", err)
				}
			})

			t.Run("matching ExpectedUpdatedAt succeeds and advances updated_at", func(t *testing.T) {
				store := newProjectStoreForTest(t)
				ctx := context.Background()
				id, expected := tc.seed(t, ctx, store)
				time.Sleep(time.Millisecond)

				got, err := tc.update(ctx, store, id, "fresh", &expected)
				if err != nil {
					t.Fatalf("update with matching ExpectedUpdatedAt: %v", err)
				}
				if !got.updatedAt.After(expected) {
					t.Fatalf("updated_at = %s, want after %s", got.updatedAt, expected)
				}
			})

			t.Run("nil ExpectedUpdatedAt keeps backward-compatible current-row OCC", func(t *testing.T) {
				store := newProjectStoreForTest(t)
				ctx := context.Background()
				id, _ := tc.seed(t, ctx, store)

				first, err := tc.update(ctx, store, id, "a", nil)
				if err != nil {
					t.Fatalf("first no-token update: %v", err)
				}
				time.Sleep(time.Millisecond)
				second, err := tc.update(ctx, store, id, "b", nil)
				if err != nil {
					t.Fatalf("second no-token update: %v", err)
				}
				if !second.updatedAt.After(first.updatedAt) {
					t.Fatalf("updated_at = %s, want after %s", second.updatedAt, first.updatedAt)
				}
			})
		})
	}
}
