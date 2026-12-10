package entityservice

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
)

// TestEntities_OCC_UpdateWithStaleVersion_ReturnsErrConflict pins that the four
// entity adapters (release, project, epic, journey) ENFORCE the if_match_version
// token they accept. Previously the token was parsed for shape then discarded,
// so a stale token silently succeeded. The contract mirrors TestDesigns_OCC_*.
func TestEntities_OCC_UpdateWithStaleVersion_ReturnsErrConflict(t *testing.T) {
	// seed creates the entity under test (creating any required parents) and
	// returns its initial record. Each case exercises the same stale-token
	// update sequence against the seeded record.
	cases := []struct {
		name string
		seed func(t *testing.T, ctx context.Context, p *Provider) entity.Record
	}{
		{
			name: "project",
			seed: func(t *testing.T, ctx context.Context, p *Provider) entity.Record {
				return mustCreate(t, ctx, p, entity.CreateOp{
					Kind: KindProject,
					Data: map[string]any{"name": "OCC Project"},
				})
			},
		},
		{
			name: "release",
			seed: func(t *testing.T, ctx context.Context, p *Provider) entity.Record {
				proj := mustCreate(t, ctx, p, entity.CreateOp{Kind: KindProject, Data: map[string]any{"name": "Rel OCC Project"}})
				return mustCreate(t, ctx, p, entity.CreateOp{
					Kind: KindRelease,
					Data: map[string]any{"project_id": proj.Ref.ID, "name": "v1"},
				})
			},
		},
		{
			name: "epic",
			seed: func(t *testing.T, ctx context.Context, p *Provider) entity.Record {
				proj := mustCreate(t, ctx, p, entity.CreateOp{Kind: KindProject, Data: map[string]any{"name": "Epic OCC Project"}})
				return mustCreate(t, ctx, p, entity.CreateOp{
					Kind: KindEpic,
					Data: map[string]any{"project_id": proj.Ref.ID, "name": "Epic"},
				})
			},
		},
		{
			name: "journey",
			seed: func(t *testing.T, ctx context.Context, p *Provider) entity.Record {
				proj := mustCreate(t, ctx, p, entity.CreateOp{Kind: KindProject, Data: map[string]any{"name": "Journey OCC Project"}})
				epic := mustCreate(t, ctx, p, entity.CreateOp{Kind: KindEpic, Data: map[string]any{"project_id": proj.Ref.ID, "name": "Journey OCC Epic"}})
				return mustCreate(t, ctx, p, entity.CreateOp{
					Kind: KindJourney,
					Data: map[string]any{"epic_id": epic.Ref.ID, "name": "Journey"},
				})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := newTestProvider(t)
			ctx := context.Background()
			rec := tc.seed(t, ctx, p)
			stale := rec.Version

			// First update with the (then-current) token succeeds and advances
			// updated_at, so the token is now stale.
			if _, err := p.Update(ctx, entity.UpdateOp{
				Ref:            rec.Ref,
				Data:           map[string]any{"description": "round 1"},
				IfMatchVersion: stale,
			}); err != nil {
				t.Fatalf("update 1: %v", err)
			}

			// Second update reusing the stale token must conflict.
			_, err := p.Update(ctx, entity.UpdateOp{
				Ref:            rec.Ref,
				Data:           map[string]any{"description": "round 2"},
				IfMatchVersion: stale,
			})
			if !errors.Is(err, apperrors.ErrConflict) {
				t.Fatalf("expected ErrConflict on stale %s OCC, got %v", tc.name, err)
			}
		})
	}
}

func mustCreate(t *testing.T, ctx context.Context, p *Provider, op entity.CreateOp) entity.Record {
	t.Helper()
	rec, err := p.Create(ctx, op)
	if err != nil {
		t.Fatalf("create %s: %v", op.Kind, err)
	}
	return rec
}
