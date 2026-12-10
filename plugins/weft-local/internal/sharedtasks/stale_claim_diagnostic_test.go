package sharedtasks_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// Embedding supplies unused ports; every lifecycle write reached here is a bug.
type diagnosticLocalStore struct {
	storage.TaskLifecycleStore
	task   model.Task
	writes int
}

func (s *diagnosticLocalStore) GetTask(context.Context, string) (*model.Task, error) {
	task := s.task
	return &task, nil
}
func (s *diagnosticLocalStore) UpdateTaskLifecycle(context.Context, string, storage.TaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return nil, model.ErrInvalid
}
func (s *diagnosticLocalStore) UpdateTaskLifecycleWithAudit(context.Context, string, storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return nil, model.ErrInvalid
}

type diagnosticCloudStore struct{ local *diagnosticLocalStore }

func (s diagnosticCloudStore) GetTask(ctx context.Context, id string) (*shared.Task, error) {
	task, err := s.local.GetTask(ctx, id)
	return sharedtasks.FromModelTask(task), err
}
func (s diagnosticCloudStore) UpdateLifecycle(context.Context, string, shared.LifecyclePatch) (*shared.Task, error) {
	s.local.writes++
	return nil, shared.ErrInvalid
}
func (s diagnosticCloudStore) UpdateLifecycleWithAudit(context.Context, string, shared.LifecyclePatch) (*shared.Task, error) {
	s.local.writes++
	return nil, shared.ErrInvalid
}

// Side-effect ports count attempted audit and agent operations, not just writes.
type diagnosticEffects struct{ calls int }

func (e *diagnosticEffects) RecordStatus(context.Context, string, shared.Status, shared.Status, string, string) error {
	e.calls++
	return nil
}
func (e *diagnosticEffects) RecordWork(context.Context, string, string, string, string) error {
	e.calls++
	return nil
}
func (e *diagnosticEffects) EnsureAgent(context.Context, string) error        { e.calls++; return nil }
func (e *diagnosticEffects) IncrementCompleted(context.Context, string) error { e.calls++; return nil }

func diagnosticWant(task *shared.Task, claim bool) string {
	if strings.TrimSpace(task.ClaimedBy) == "" && (task.Status == shared.StatusClaimed || task.Status == shared.StatusInProgress) {
		suffix := "forbidden"
		if claim {
			suffix = "conflict"
		}
		return fmt.Sprintf("task %s has a stale (empty) claim in status %q; any agent may release it: run tasks release, then tasks claim: %s", task.ID, task.Status, suffix)
	}
	if claim {
		return fmt.Sprintf("task %s is already claimed by %q: conflict", task.ID, task.ClaimedBy)
	}
	return fmt.Sprintf("task %s is claimed by %q, not %q: forbidden", task.ID, task.ClaimedBy, "requesting-agent")
}

func TestSharedHandler_StaleEmptyClaimDiagnosticsByPlugin(t *testing.T) {
	for _, wiring := range []string{"local_adapter", "cloud_strict"} {
		for _, op := range []string{"Claim", "Complete"} {
			for _, status := range []shared.Status{shared.StatusClaimed, shared.StatusInProgress} {
				for name, owner := range map[string]string{"empty": "", "ascii": " \t\n", "unicode": "\u2003\u00a0", "foreign": "foreign-owner", "padded_foreign": " foreign-owner "} {
					t.Run(wiring+"/"+op+"/"+string(status)+"/"+name, func(t *testing.T) {
						before := model.Task{ID: "task", Status: model.TaskStatus(status), ClaimedBy: owner, UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
						store := &diagnosticLocalStore{task: before}
						h := sharedtasks.New(sharedtasks.LocalDeps{LifecycleStore: store})
						if wiring == "cloud_strict" {
							h = &shared.Handler{Store: diagnosticCloudStore{local: store}, Auth: shared.StrictOwnerAuthorizer{}, Process: shared.DefaultProcessResolver{}, Now: time.Now}
						}
						effects := &diagnosticEffects{}
						h.Audit, h.Agents = effects, effects
						actor := shared.Actor{AgentID: "requesting-agent"}
						var err error
						sentinel := shared.ErrForbidden
						if op == "Claim" {
							var result *shared.ClaimResult
							result, err = h.Claim(context.Background(), before.ID, actor)
							sentinel = shared.ErrConflict
							if result == nil || !result.AlreadyClaimed || result.PreviousStatus != status || !reflect.DeepEqual(result.Task, sharedtasks.FromModelTask(&before)) {
								t.Fatalf("claim result changed: %+v", result)
							}
						} else {
							result, completeErr := h.Complete(context.Background(), before.ID, "done", actor)
							err = completeErr
							if result != nil {
								t.Fatalf("refused completion returned result: %+v", result)
							}
						}
						want := diagnosticWant(sharedtasks.FromModelTask(&before), op == "Claim")
						if !errors.Is(err, sentinel) || err.Error() != want {
							t.Errorf("error = %v, want %s", err, want)
						}
						if store.writes != 0 || effects.calls != 0 || !reflect.DeepEqual(store.task, before) {
							t.Fatal("refusal mutated task")
						}
					})
				}
			}
		}
	}
}

func TestLocalAuthorizer_StaleEmptyClaimDiagnostic(t *testing.T) {
	auth := sharedtasks.New(sharedtasks.LocalDeps{}).Auth
	for _, status := range []shared.Status{shared.StatusClaimed, shared.StatusInProgress, shared.StatusTodo, shared.StatusCompleted} {
		for name, owner := range map[string]string{"empty": "", "ascii": " \t\n", "unicode": "\u2003", "foreign": "foreign-owner", "padded_foreign": " foreign-owner "} {
			t.Run(string(status)+"/"+name, func(t *testing.T) {
				task := &shared.Task{ID: "task", Status: status, ClaimedBy: owner}
				err := auth.AuthorizeTask(context.Background(), shared.OpComplete, shared.Actor{AgentID: "requesting-agent"}, task)
				want := diagnosticWant(task, false)
				if !errors.Is(err, shared.ErrForbidden) || err.Error() != want {
					t.Errorf("AuthorizeTask = %v, want %s", err, want)
				}
			})
		}
	}
	for _, owner := range []string{"", " \t", "owner"} {
		for _, actor := range []string{owner, taskpolicy.CoordinatorAgentID} {
			task := &shared.Task{ID: "task", Status: shared.StatusInProgress, ClaimedBy: owner}
			if err := auth.AuthorizeTask(context.Background(), shared.OpComplete, shared.Actor{AgentID: actor}, task); err != nil {
				t.Errorf("existing admission changed: %v", err)
			}
			task.LockedBy = "other-runtime"
			err := auth.AuthorizeTask(context.Background(), shared.OpComplete, shared.Actor{AgentID: actor}, task)
			want := "task task is locked by worker runtime \"other-runtime\" — completion is managed by the gate pipeline. Your job is to produce the work; exit cleanly and the worker will evaluate gates and complete the task: forbidden"
			if !errors.Is(err, shared.ErrForbidden) || err.Error() != want {
				t.Errorf("lock diagnostic changed: %v", err)
			}
		}
	}
	if err := auth.AuthorizeTask(context.Background(), shared.OpClaim, shared.Actor{}, &shared.Task{Status: shared.StatusInProgress}); err != nil {
		t.Fatalf("claim authorization changed: %v", err)
	}
}
