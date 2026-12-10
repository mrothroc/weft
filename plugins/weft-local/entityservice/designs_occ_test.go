package entityservice

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
)

func TestDesigns_OCC_UpdateWithStaleVersion_ReturnsErrConflict(t *testing.T) {
	p, store := newTestProviderWithAudit(t)
	ctx := context.Background()
	taskRef := seedTaskForDesign(t, p, store)
	rec, err := p.Create(ctx, entity.CreateOp{
		Kind: KindDesign,
		Data: map[string]any{"task_id": taskRef.ID, "content": validDesignContent},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	staleVersion := rec.Version

	if _, err := p.Update(ctx, entity.UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"content": validDesignContent + "\nround 1"},
		IfMatchVersion: staleVersion,
	}); err != nil {
		t.Fatalf("update 1: %v", err)
	}

	_, err = p.Update(ctx, entity.UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"content": validDesignContent + "\nround 2"},
		IfMatchVersion: staleVersion,
	})
	if !errors.Is(err, apperrors.ErrConflict) {
		t.Fatalf("expected ErrConflict on stale design OCC, got %v", err)
	}
}
