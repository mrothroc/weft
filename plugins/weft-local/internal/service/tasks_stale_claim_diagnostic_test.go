package service

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// Legacy malformed rows are read snapshots, not writes bypassing invariants.
type diagnosticServiceStore struct {
	storage.Store
	task   model.Task
	writes int
}

func (s *diagnosticServiceStore) GetTask(context.Context, string) (*model.Task, error) {
	task := s.task
	return &task, nil
}
func (s *diagnosticServiceStore) UpdateTaskLifecycle(context.Context, string, storage.TaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return nil, model.ErrInvalid
}
func (s *diagnosticServiceStore) UpdateTaskLifecycleWithAudit(context.Context, string, storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return nil, model.ErrInvalid
}

func TestTaskService_StaleEmptyClaimDiagnostics(t *testing.T) {
	for _, op := range []string{"Claim", "Complete"} {
		for _, status := range []model.TaskStatus{model.TaskStatusClaimed, model.TaskStatusInProgress} {
			for name, owner := range map[string]string{"empty": "", "ascii": " \t\n", "unicode": "\u2003", "foreign": "foreign-owner", "padded_foreign": " foreign-owner "} {
				t.Run(op+"/"+string(status)+"/"+name, func(t *testing.T) {
					before := model.Task{ID: "task", Status: status, ClaimedBy: owner}
					store := &diagnosticServiceStore{task: before}
					svc := NewTaskService(DepsFromFullStore(store), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(nil, "")))
					var got *model.Task
					var err error
					modelSentinel, sharedSentinel, suffix := model.ErrForbidden, shared.ErrForbidden, "forbidden"
					want := fmt.Sprintf("task %s is claimed by %q, not %q: forbidden", before.ID, owner, "requesting-agent")
					if op == "Claim" {
						got, err = svc.Claim(context.Background(), before.ID, "requesting-agent")
						modelSentinel, sharedSentinel, suffix = model.ErrConflict, shared.ErrConflict, "conflict"
						want = fmt.Sprintf("task %s is already claimed by %q: conflict", before.ID, owner)
					} else {
						got, err = svc.Complete(context.Background(), before.ID, "requesting-agent", "done")
					}
					if strings.TrimSpace(owner) == "" {
						want = fmt.Sprintf("task %s has a stale (empty) claim in status %q; any agent may release it: run tasks release, then tasks claim: %s", before.ID, status, suffix)
					}
					if !errors.Is(err, modelSentinel) || !errors.Is(err, sharedSentinel) || err.Error() != want {
						t.Errorf("error = %v, want %s with shared/model sentinels", err, want)
					}
					if got != nil || store.writes != 0 || !reflect.DeepEqual(store.task, before) {
						t.Fatal("refusal changed task")
					}
				})
			}
		}
	}
}

// Reaching the write port proves the service still skips input validation and
// permits raw-equal blank identities; the test store refuses persistence.
func TestTaskService_StaleClaimRawEqualityUnchanged(t *testing.T) {
	for name, owner := range map[string]string{"empty": "", "whitespace": " \t"} {
		t.Run(name, func(t *testing.T) {
			store := &diagnosticServiceStore{task: model.Task{ID: "task", Status: model.TaskStatusInProgress, ClaimedBy: owner}}
			svc := NewTaskService(DepsFromFullStore(store), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(nil, "")))
			_, err := svc.Complete(context.Background(), "task", owner, "")
			if store.writes != 1 || !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "completing task") {
				t.Fatalf("existing raw-equality/input contract changed: writes=%d err=%v", store.writes, err)
			}
		})
	}
}
