package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func TestCompletionDefinitionStrictMetadata(t *testing.T) {
	cause := errors.New("project reader unavailable")
	lookup := NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{err: cause}, "")
	_, err := lookup.CompletionDefinitionForTask(t.Context(), &model.Task{ProjectID: "project"})
	if !errors.Is(err, cause) {
		t.Fatalf("project failure hidden: %v", err)
	}
	lookup = NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{}, "")
	if _, err := lookup.CompletionDefinitionForTask(t.Context(), &model.Task{ProjectID: "missing"}); !errors.Is(err, model.ErrNotFound) {
		t.Fatalf("missing project = %v", err)
	}
	for _, name := range []string{"", "unknown-process"} {
		lookup = NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{project: &model.Project{ProcessName: name}}, "")
		def, err := lookup.CompletionDefinitionForTask(t.Context(), &model.Task{ProjectID: "project"})
		if name == "" {
			if err != nil || def.Name != model.TaskProcessName {
				t.Fatalf("default=%+v %v", def, err)
			}
		} else if err == nil {
			t.Fatal("unknown process became default")
		}
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte("invalid: ["), 0600); err != nil {
		t.Fatal(err)
	}
	lookup = NewWorkflowProcessDefinitionLookup(&fakeProjectGetter{project: &model.Project{}}, root)
	if _, err := lookup.CompletionDefinitionForTask(t.Context(), &model.Task{ProjectID: "project"}); err == nil {
		t.Fatal("malformed workflow became default")
	}
}

func TestCompletionMissingWiringRefuses(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	svc.completionDefinitions = nil
	_, err = svc.Complete(t.Context(), task.ID, "owner", "done")
	var refusal *shared.CompletionRefusalError
	if !errors.As(err, &refusal) || refusal.Reason != "process_resolution_unavailable" || !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("missing lookup=%v", err)
	}
	after, err := svc.Get(t.Context(), task.ID)
	if err != nil || after.Status != model.TaskStatusClaimed {
		t.Fatalf("refusal wrote %+v %v", after, err)
	}
}

func TestCompletionInTransactionUsesBoundProjectStore(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err = store.WithTx(ctx, func(tx storage.Store) error {
		_, err := svc.InTransaction(tx).Complete(ctx, task.ID, "owner", "done")
		return err
	})
	if err != nil {
		t.Fatalf("transactional Complete=%v", err)
	}
}

func TestCompletionRetryReceiptErrorAndBlankActor(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	if _, err := svc.Complete(t.Context(), task.ID, "owner", "done"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Complete(t.Context(), task.ID, "", ""); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("blank retry=%v", err)
	}
	cause := errors.New("history unavailable")
	svc.deps.Audit.StatusLog = completionReceiptFailure{StatusLogStore: store, err: cause}
	if _, err := svc.Complete(t.Context(), task.ID, "owner", "done"); !errors.Is(err, cause) {
		t.Fatalf("receipt read error hidden: %v", err)
	}
}

type completionReceiptFailure struct {
	storage.StatusLogStore
	err error
}

func (s completionReceiptFailure) ListStatusTransitions(context.Context, storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return nil, s.err
}

func TestCompletionRetryConcurrentSingleConnection(t *testing.T) {
	for _, ambient := range []bool{false, true} {
		t.Run(fmt.Sprint(ambient), func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			if got := store.DB().Stats().MaxOpenConnections; got != 1 {
				t.Fatalf("MaxOpenConnections=%d want 1", got)
			}
			task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "concurrent retry"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Claim(t.Context(), task.ID, "owner"); err != nil {
				t.Fatal(err)
			}
			enterCheckedWorkForTest(t, svc, task.ID)
			first, err := svc.Complete(t.Context(), task.ID, "owner", "original")
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			start := make(chan struct{})
			var wg sync.WaitGroup
			failures := make(chan error, 16)
			for i := 0; i < 16; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					for j := 0; j < 4; j++ {
						retry := func(bound *TaskService) error {
							got, err := bound.Complete(ctx, task.ID, "owner", "retry")
							if err == nil && (got == nil || !got.UpdatedAt.Equal(first.UpdatedAt) || !got.CompletedAt.Equal(*first.CompletedAt)) {
								return fmt.Errorf("retry changed snapshot")
							}
							return err
						}
						var err error
						if ambient {
							err = store.WithTx(ctx, func(tx storage.Store) error { return retry(svc.InTransaction(tx)) })
						} else {
							err = retry(svc)
						}
						if err != nil {
							failures <- err
							return
						}
					}
				}()
			}
			close(start)
			wg.Wait()
			close(failures)
			for err := range failures {
				t.Errorf("single-connection retry: %v", err)
			}
			history, err := store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: task.ID})
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, row := range history {
				if row.ToStatus == "completed" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("completion history=%d want 1", count)
			}
			if stats := store.DB().Stats(); stats.InUse != 0 || stats.OpenConnections > 1 || stats.MaxOpenConnections != 1 {
				t.Fatalf("retry connection limits changed: %+v", stats)
			}
		})
	}
}

type completionReceiptRace struct {
	storage.StatusLogStore
	write func()
}

func (r completionReceiptRace) ListStatusTransitions(ctx context.Context, f storage.StatusLogFilter) ([]model.StatusTransition, error) {
	rows, err := r.StatusLogStore.ListStatusTransitions(ctx, f)
	if err == nil {
		r.write()
	}
	return rows, err
}
func TestCompletionRetryRechecksVersion(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "retry race"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	if _, err = svc.Complete(t.Context(), task.ID, "owner", "original"); err != nil {
		t.Fatal(err)
	}
	svc.deps.Audit.StatusLog = completionReceiptRace{StatusLogStore: store, write: func() {
		_, err := store.DB().Exec("UPDATE tasks SET status='todo', updated_at=? WHERE id=?", "2099-01-01T00:00:00.000000000Z", task.ID)
		if err != nil {
			t.Fatal(err)
		}
	}}
	if _, err = svc.Complete(t.Context(), task.ID, "owner", "retry"); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale retry=%v want conflict", err)
	}
}

func TestCompletionRetryRejectsPriorCompletionReceipt(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "completion epochs"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	if _, err = svc.Complete(t.Context(), task.ID, "owner", "first completion"); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.TransitionTask(t.Context(), task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Force: true, ChangedBy: "operator", Reason: "reopen"}); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Claim(t.Context(), task.ID, "next-owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	current, err := svc.TransitionTask(t.Context(), task.ID, TaskTransitionCommand{Status: model.TaskStatusCompleted, Force: true, ChangedBy: "next-owner", Reason: "legacy completion"})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a legacy terminal row whose latest completion has no receipt.
	if _, err = store.DB().Exec(`DELETE FROM task_status_log WHERE task_id=? AND to_status='completed' AND changed_by=?`, task.ID, "next-owner"); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: task.ID, Descending: true})
	if err != nil {
		t.Fatal(err)
	}
	var prior *model.StatusTransition
	for i := range rows {
		if rows[i].ToStatus == string(model.TaskStatusCompleted) {
			prior = &rows[i]
			break
		}
	}
	if prior == nil || prior.ChangedBy != "owner" || current.CompletedAt == nil || !prior.ChangedAt.Before(*current.CompletedAt) {
		t.Fatal("fixture did not leave a prior completion receipt")
	}
	if _, err = svc.Complete(t.Context(), task.ID, "owner", "stale retry"); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("stale receipt authorized an earlier completer: %v", err)
	}
}

func TestCompletionRetryAfterBodyEdit(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, store), Title: "editable completion"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Claim(t.Context(), task.ID, "owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	completed, err := svc.Complete(t.Context(), task.ID, "owner", "original")
	if err != nil {
		t.Fatal(err)
	}
	description := "updated after completion"
	edited, err := svc.UpdateData(t.Context(), task.ID, TaskDataUpdate{Fields: TaskDataFields{Description: &description}, ExpectedUpdatedAt: &completed.UpdatedAt})
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Complete(t.Context(), task.ID, "owner", "retry")
	if err != nil {
		t.Fatal(err)
	}
	if got.Description != description || !got.UpdatedAt.Equal(edited.UpdatedAt) || !got.CompletedAt.Equal(*completed.CompletedAt) {
		t.Fatal("retry changed or lost the edited completion snapshot")
	}
}
