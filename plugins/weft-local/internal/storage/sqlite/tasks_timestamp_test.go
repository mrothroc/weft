package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestTaskTimestampIsolation(t *testing.T) {
	for _, column := range []string{"created_at", "updated_at", "claimed_at", "completed_at"} {
		t.Run(column, func(t *testing.T) {
			ctx := context.Background()
			s := newTaskStoreForTest(t)
			project, err := s.CreateProject(ctx, model.CreateProject{Name: "timestamps"})
			if err != nil {
				t.Fatal(err)
			}
			bad, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "bad"})
			if err != nil {
				t.Fatal(err)
			}
			good, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "good"})
			if err != nil {
				t.Fatal(err)
			}
			rows, err := s.ListTasks(ctx, storage.TaskFilter{})
			if err != nil || len(rows) != 2 {
				t.Fatalf("positive control: rows=%v err=%v", rows, err)
			}
			for _, value := range []string{"2026-09-16 18:03:54", "2026-09-16T18:03:54.1Z", "2026-09-16T18:03:54.120000000+00:00"} {
				if _, err := s.db.Exec("UPDATE tasks SET "+column+" = ? WHERE id = ?", value, bad.ID); err != nil {
					t.Fatal(err)
				}
				_, err := s.GetTask(ctx, bad.ID)
				if _, parseErr := time.Parse(time.RFC3339Nano, value); parseErr != nil {
					for _, want := range []string{bad.ID, column, value, "RFC3339 with 9 fractional digits"} {
						if err == nil || !strings.Contains(err.Error(), want) {
							t.Fatalf("get error=%v, missing %q", err, want)
						}
					}
				} else if err != nil {
					t.Fatalf("get parseable task %s: %v", bad.ID, err)
				}
				rows, err = s.ListTasks(ctx, storage.TaskFilter{})
				if err == nil || len(rows) != 1 || rows[0].ID != good.ID {
					t.Fatalf("partial: rows=%v err=%v", rows, err)
				}
				var stored string
				if err := s.db.QueryRow("SELECT "+column+" FROM tasks WHERE id = ?", bad.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != value {
					t.Fatalf("read repaired %q to %q", value, stored)
				}
			}
		})
	}
}

func TestTaskTimestampLexicalOrder(t *testing.T) {
	ctx := context.Background()
	s := newTaskStoreForTest(t)
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "sort"})
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 3)
	for _, value := range []string{"2026-09-16T18:03:54.100000000Z", "2026-09-16T18:03:54.120000000Z", "2026-09-16T18:03:54.1Z"} {
		task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: value})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, task.ID)
		if _, err := s.db.Exec("UPDATE tasks SET created_at = ? WHERE id = ?", value, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.ListTasks(ctx, storage.TaskFilter{Limit: 1})
	if err == nil || len(rows) != 1 || rows[0].ID != ids[1] {
		t.Fatalf("first readable page: %v, %v", rows, err)
	}
	rows, err = s.ListTasks(ctx, storage.TaskFilter{Limit: 1, Offset: 1})
	if err == nil || len(rows) != 1 || rows[0].ID != ids[0] {
		t.Fatalf("second readable page: %v, %v", rows, err)
	}
}

// TestTaskTimestampReadTolerance proves the intentional get/list asymmetry on
// the same persisted row, including preservation of its original spelling.
func TestTaskTimestampReadTolerance(t *testing.T) {
	ctx := context.Background()
	s := newTaskStoreForTest(t)
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "read-tolerance"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "non-canonical"})
	if err != nil {
		t.Fatal(err)
	}
	value := "2026-09-16T18:03:54.1Z"
	if _, err := s.db.Exec("UPDATE tasks SET updated_at = ? WHERE id = ?", value, task.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("readable task %s: %v", task.ID, err)
	}
	want := time.Date(2026, 9, 16, 18, 3, 54, 100000000, time.UTC)
	if got.ID != task.ID || !got.UpdatedAt.Equal(want) {
		t.Fatalf("task %s: got id=%s updated_at=%s, want %s", task.ID, got.ID, got.UpdatedAt, want)
	}
	rows, err := s.ListTasks(ctx, storage.TaskFilter{})
	var isolation *TaskIsolationError
	if !errors.As(err, &isolation) || len(rows) != 0 || len(isolation.IsolatedTasks) != 1 {
		t.Fatalf("list task %s: rows=%v err=%v", task.ID, rows, err)
	}
	detail := isolation.IsolatedTasks[0]
	if detail.TaskID != task.ID || detail.Column != "updated_at" || detail.Value != value {
		t.Fatalf("list task %s: isolation=%+v", task.ID, detail)
	}
	var stored string
	if err := s.db.QueryRow("SELECT updated_at FROM tasks WHERE id = ?", task.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != value {
		t.Fatalf("task %s: read rewrote %q to %q", task.ID, value, stored)
	}
}

func TestTaskTimestampUnparseableGet(t *testing.T) {
	ctx := context.Background()
	s := newTaskStoreForTest(t)
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "unparseable"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "unparseable"})
	if err != nil {
		t.Fatal(err)
	}
	value := "2026-09-16 18:03:54"
	if _, err := s.db.Exec("UPDATE tasks SET updated_at = ? WHERE id = ?", value, task.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.GetTask(ctx, task.ID)
	var detail *TimestampParseError
	if !errors.As(err, &detail) {
		t.Fatalf("task %s: expected TimestampParseError, got %T: %v", task.ID, err, err)
	}
	if detail.TaskID != task.ID || detail.Column != "updated_at" || detail.Value != value ||
		detail.ExpectedFormat != "RFC3339 with 9 fractional digits in UTC (YYYY-MM-DDTHH:MM:SS.000000000Z)" {
		t.Fatalf("task %s: error detail=%+v", task.ID, detail)
	}
	for _, want := range []string{task.ID, "updated_at", value, detail.ExpectedFormat, TaskTimestampRecovery} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("task %s: error=%v, missing %q", task.ID, err, want)
		}
	}
}
