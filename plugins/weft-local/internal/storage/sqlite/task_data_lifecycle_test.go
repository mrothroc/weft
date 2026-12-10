package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func b5SQLiteFixture(t *testing.T) (*SQLiteStore, *model.Task) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	s := newTestStore(t)
	project, err := s.CreateProject(context.Background(), model.CreateProject{Name: "combined"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(context.Background(), model.CreateTask{ProjectID: project.ID, Title: "original", Description: "original description", AssignedTo: "owner", EstimatedHours: 3})
	if err != nil {
		t.Fatal(err)
	}
	return s, task
}
func b5SQLiteTask(t *testing.T, s *SQLiteStore, id string) *model.Task {
	t.Helper()
	got, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func TestTaskDataAndLifecycle_OneCAS(t *testing.T) {
	s, before := b5SQLiteFixture(t)
	before = enterCheckedSQLiteWork(t, s, before)
	ctx := context.Background()
	if _, err := s.DB().Exec(`CREATE TABLE b5_composite_updates(version TEXT); CREATE TRIGGER b5_composite_count AFTER UPDATE ON tasks BEGIN INSERT INTO b5_composite_updates VALUES(NEW.updated_at); END`); err != nil {
		t.Fatal(err)
	}
	empty, title, zero, status, now := "", "new title", float64(0), model.TaskStatusCompleted, time.Now()
	at := &now
	var noClaim *time.Time
	var got *model.Task
	err := s.WithTx(ctx, func(tx storage.Store) error {
		var err error
		got, err = tx.(storage.TaskDataLifecycleStore).UpdateTaskDataAndLifecycle(ctx, before.ID, model.UpdateTaskData{Title: &title, AssignedTo: &empty, EstimatedHours: &zero}, sqliteTaskLifecycleUpdate{status: &status, completedAt: &at, claimedBy: &empty, claimedAt: &noClaim, expectedUpdatedAt: &before.UpdatedAt})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != title || got.Description != before.Description || got.AssignedTo != "" || got.EstimatedHours != 0 || got.Status != status || got.CompletedAt == nil || !got.CompletedAt.Equal(now) {
		t.Fatalf("merged=%+v", got)
	}
	if !reflect.DeepEqual(got, b5SQLiteTask(t, s, before.ID)) {
		t.Fatal("returned/persisted mismatch")
	}
	var count int
	var version string
	if err := s.DB().QueryRow(`SELECT count(*),max(version) FROM b5_composite_updates`).Scan(&count, &version); err != nil {
		t.Fatal(err)
	}
	if count != 1 || version != timefmt.Format(got.UpdatedAt) {
		t.Fatalf("count=%d version=%s", count, version)
	}
	// Explicit null clears completion on exit; omitted data remains unchanged.
	todo := model.TaskStatusTodo
	var nilTime *time.Time
	err = s.WithTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.TaskDataLifecycleStore).UpdateTaskDataAndLifecycle(ctx, got.ID, model.UpdateTaskData{}, sqliteTaskLifecycleUpdate{status: &todo, completedAt: &nilTime, expectedUpdatedAt: &got.UpdatedAt})
		return err
	})
	if err != nil || b5SQLiteTask(t, s, before.ID).CompletedAt != nil {
		t.Fatalf("completion exit err=%v", err)
	}
}
func TestTaskDataAndLifecycle_ExpectedVersion(t *testing.T) {
	for _, name := range []string{"nil_lifecycle", "missing", "zero", "data_token", "stale", "fresh"} {
		t.Run(name, func(t *testing.T) {
			s, before := b5SQLiteFixture(t)
			expected := before.UpdatedAt
			title := "new"
			status := model.TaskStatusNeedsDesign
			data := model.UpdateTaskData{Title: &title}
			var patch storage.TaskLifecycleUpdate = sqliteTaskLifecycleUpdate{status: &status, expectedUpdatedAt: &expected}
			want := model.ErrInvalid
			switch name {
			case "nil_lifecycle":
				patch = nil
			case "missing":
				patch = sqliteTaskLifecycleUpdate{status: &status}
			case "zero":
				expected = time.Time{}
			case "data_token":
				data.ExpectedUpdatedAt = &expected
			case "stale":
				marker := "committed winner"
				var err error
				before, err = s.UpdateTask(context.Background(), before.ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &before.UpdatedAt})
				if err != nil {
					t.Fatal(err)
				}
				want = model.ErrConflict
			}
			err := s.WithTx(context.Background(), func(tx storage.Store) error {
				_, err := tx.(storage.TaskDataLifecycleStore).UpdateTaskDataAndLifecycle(context.Background(), before.ID, data, patch)
				return err
			})
			after := b5SQLiteTask(t, s, before.ID)
			if name == "fresh" {
				if err != nil || after.Title != title || after.Status != status {
					t.Fatalf("after=%+v err=%v", after, err)
				}
				return
			}
			if !errors.Is(err, want) || !reflect.DeepEqual(before, after) {
				t.Fatalf("after=%+v err=%v want=%v", after, err, want)
			}
		})
	}
}
func TestTaskDataAndLifecycle_Rollback(t *testing.T) {
	s, before := b5SQLiteFixture(t)
	ctx := context.Background()
	agent, err := s.GetOrCreateAgent(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: agent.ID, TaskID: before.ID, RepoRoot: t.TempDir(), ExecutionSource: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	// Exports are enabled only under this test's temp root.
	s.exportEnabled = true
	s.projectRoot = t.TempDir()
	if err := exportEntity(s.projectRoot, "tasks", before.ID, before); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.projectRoot, ".weft", "tasks", before.ID+".json")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`CREATE TRIGGER b5_storage_fail_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B5 storage audit rejected'); END`); err != nil {
		t.Fatal(err)
	}
	title, description, status := "new", "new description", model.TaskStatusBlocked
	err = s.WithTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.TaskDataLifecycleStore).UpdateTaskDataAndLifecycle(ctx, before.ID, model.UpdateTaskData{Title: &title, Description: &description}, sqliteTaskLifecycleUpdate{status: &status, expectedUpdatedAt: &before.UpdatedAt})
		if err != nil {
			return err
		}
		_, err = tx.CreateStatusTransition(ctx, model.CreateStatusTransition{TaskID: before.ID, FromStatus: string(before.Status), ToStatus: string(status), ChangedBy: "owner", Reason: "combined"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "B5 storage audit rejected") {
		t.Fatalf("want SQL audit failure, got %v", err)
	}
	if !reflect.DeepEqual(before, b5SQLiteTask(t, s, before.ID)) {
		t.Fatal("task survived rollback")
	}
	after, err := s.GetWorkSession(ctx, session.ID)
	if err != nil || !reflect.DeepEqual(session, after) {
		t.Fatalf("session=%+v err=%v", after, err)
	}
	exported, err := os.ReadFile(path)
	if err != nil || string(original) != string(exported) {
		t.Fatalf("export survived rollback: err=%v", err)
	}
	rows, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: before.ID})
	if err != nil || len(rows) != 0 {
		t.Fatalf("history=%+v err=%v", rows, err)
	}
}
