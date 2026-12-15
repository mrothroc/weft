package sqlite

import (
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskAttestationPairAppendOrder(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "pair"})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, body := range []string{"old", "current", "malformed", ""} {
		row, err := s.CreateReviewResult(ctx, model.CreateReviewResult{TaskID: task.ID, ReviewType: model.ReviewTypeCode, Verdict: "approved", FindingsJSON: "[]", EvidenceJSON: body})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, row.ID)
	}
	if _, err := TaskCodePair(ctx, s, task.ID); err == nil {
		t.Fatal("accepted non-transactional store")
	}
	if err := storage.ReadTx(ctx, s, func(tx storage.Store) error {
		rows, err := TaskCodePair(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if len(rows) != 2 || rows[0].ID != ids[2] || rows[1].ID != ids[1] {
			t.Errorf("wrong pair: %+v", rows)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
