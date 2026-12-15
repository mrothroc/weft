package service

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestLandAuditReplayAcrossPages(t *testing.T) {
	ctx := t.Context()
	s, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "audit"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: p.ID, Title: "audit"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		log := model.CreateWorkLog{TaskID: task.ID, AgentName: "operator", EventType: "progress", Summary: "ordinary notes"}
		for i := 0; i < 130; i++ {
			if _, err := tx.CreateWorkLog(ctx, log); err != nil {
				return err
			}
		}
		log.Summary = `{"land_version":1,"operation_id":"op"}`
		saved, err := tx.CreateWorkLog(ctx, log)
		if err != nil {
			return err
		}
		id, err := findLandAudit(ctx, tx, "op", task.ID, log.Summary)
		if err != nil || id != saved.ID {
			t.Errorf("lost replay: %q %v", id, err)
		}
		if _, err := findLandAudit(ctx, tx, "op", task.ID, "different"); err == nil {
			t.Error("operation reused for different evidence")
		}
		if _, err := findLandAudit(ctx, tx, "op", "other", log.Summary); err == nil {
			t.Error("operation reused for another task")
		}
		if _, err := tx.CreateWorkLog(ctx, log); err != nil {
			return err
		}
		if _, err := findLandAudit(ctx, tx, "op", task.ID, log.Summary); err == nil {
			t.Error("ambiguous audit accepted")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
