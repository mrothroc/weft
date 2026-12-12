package service

import (
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestHumanDecisionConflictType(t *testing.T) {
	_, store := newPluginTestTaskService(t)
	project := createProjectForPluginTasks(t, store)
	svc := HumanDecisions{Store: store}
	ctx := t.Context()
	r, err := svc.Request(ctx, project, "Choose", []model.HumanDecisionOption{{Key: "a", Label: "same"}, {Key: "b", Label: "same"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.AnswerHumanDecision(ctx, r.ID, "a", " exact ", "human"); err != nil {
		t.Fatal(err)
	}
	for _, choice := range []struct{ key, note string }{{"b", " exact "}, {"a", "exact"}} {
		_, err = svc.AnswerHumanDecision(ctx, r.ID, choice.key, choice.note, "human")
		var conflict *model.DecisionAnswerConflict
		if !errors.As(err, &conflict) || !errors.Is(err, model.ErrConflict) || conflict.RequestID != r.ID || conflict.State != "answered" {
			t.Fatalf("missing typed conflict: %v", err)
		}
	}
}
