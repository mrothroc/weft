package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestStructuralDesignVerdictsRoundTrip(t *testing.T) {
	root := t.TempDir()
	s, err := New(filepath.Join(root, "structural.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	ctx := context.Background()
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "structural"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: p.ID, Title: "structural"})
	if err != nil {
		t.Fatal(err)
	}
	for _, verdict := range []string{model.ReviewVerdictStructuralPreconditionPassed, model.ReviewVerdictUnableToEvaluate} {
		r, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: task.ID, ReviewType: model.ReviewTypeDesign, Verdict: verdict, FindingsJSON: "[]", EvidenceJSON: `{"kind":"design_structural_review","version":1}`})
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.GetReviewResult(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Verdict != verdict || got.EvidenceJSON != r.EvidenceJSON || got.Score != 0 {
			t.Fatalf("structural receipt changed: %+v", got)
		}
	}
}
