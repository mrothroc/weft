package sqlite

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestHumanDecisionConditionalSettlement(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "test"})
	if err != nil {
		t.Fatal(err)
	}
	now := timefmt.Format(time.Now())
	err = s.WithTx(ctx, func(tx storage.Store) error {
		port := tx.(storage.HumanDecisionTx)
		r := model.HumanDecisionRequest{ID: "p.example", ProjectID: p.ID, SubjectKind: "project", Question: "Choose", Options: []model.HumanDecisionOption{{Key: "a", Label: "A"}}, RequestedBy: "operator", CreatedAt: now, UpdatedAt: now}
		if err := port.CreateHumanDecision(ctx, &r); err != nil {
			return err
		}
		r.State = "cancelled"
		r.Cancellation = &model.DecisionCancellation{Actor: "operator", CancelledAt: now}
		if err := port.SettleHumanDecision(ctx, &r); !errors.Is(err, model.ErrConflict) {
			t.Fatalf("stale revision: %v", err)
		}
		r.Revision = 1
		if err := port.SettleHumanDecision(ctx, &r); err != nil {
			return err
		}
		r.Cancellation.Note = "changed"
		if err := port.SettleHumanDecision(ctx, &r); !errors.Is(err, model.ErrConflict) {
			t.Fatalf("terminal write: %v", err)
		}
		saved, err := port.GetHumanDecision(ctx, r.ID)
		if err != nil || saved.Revision != 2 || saved.Cancellation == nil || saved.Cancellation.Note != "" {
			t.Fatalf("lost receipt: %+v %v", saved, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
