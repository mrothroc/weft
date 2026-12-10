package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

func TestRequireAudit_UnsetPreservesExistingBehavior(t *testing.T) {
	for _, arm := range []string{"omitted", "false", "skip", "required"} {
		t.Run(arm, func(t *testing.T) {
			svc, store, task := b4ServiceFixture(t)
			before := b4ServiceHistory(t, store, task.ID)
			auditCalls := 0
			svc.deps.Audit.StatusLog = &requiredAuditCounter{StatusLogStore: store, calls: &auditCalls}
			if _, err := store.DB().Exec(`CREATE TRIGGER fail_required_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(ABORT,'injected history failure'); END`); err != nil {
				t.Fatal(err)
			}
			c := TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, ChangedBy: "reviewer", Reason: "audit control", ExpectedUpdatedAt: &task.UpdatedAt}
			if arm == "false" {
				c.RequireAudit = false
			}
			if arm == "skip" {
				c.SkipAudit = true
			}
			var result *model.Task
			var err error
			if arm == "required" {
				c.RequireAudit = true
				err = store.WithTx(context.Background(), func(tx storage.Store) error {
					var e error
					bound := svc.InTransaction(tx)
					bound.deps.Audit.StatusLog = &requiredAuditCounter{StatusLogStore: tx, calls: &auditCalls}
					result, e = bound.TransitionTask(context.Background(), task.ID, c)
					return e
				})
			} else {
				result, err = svc.TransitionTask(context.Background(), task.ID, c)
			}
			got := b4ServiceGet(t, store, task.ID)
			if arm == "required" {
				if err == nil || !strings.Contains(err.Error(), "injected history failure") || result != nil {
					t.Fatalf("mandatory history failure swallowed: result=%+v err=%v", result, err)
				}
				b4ServiceSame(t, task, got)
			} else {
				if err != nil || result == nil || got.Status != model.TaskStatusNeedsDesign || !reflect.DeepEqual(result, got) || got.UpdatedAt.Equal(task.UpdatedAt) {
					t.Fatalf("ordinary audit behavior changed: %+v %v", result, err)
				}
			}
			wantCalls := 1
			if arm == "skip" {
				wantCalls = 0
			}
			if auditCalls != wantCalls {
				t.Fatalf("audit attempts=%d want=%d", auditCalls, wantCalls)
			}
			if !reflect.DeepEqual(before, b4ServiceHistory(t, store, task.ID)) {
				t.Fatal("failed or skipped audit added history")
			}
		})
	}
}

func TestRequireAudit_RefusesMissingTransactionSkipAndPolicyBinding(t *testing.T) {
	svc, store, task := b4ServiceFixture(t)
	c := TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, RequireAudit: true}
	_, err := svc.TransitionTask(context.Background(), task.ID, c)
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "transaction_required") {
		t.Fatalf("missing transaction: %v", err)
	}
	for _, arm := range []string{"skip", "missing_store", "unbound_policy", "nil_factory"} {
		t.Run(arm, func(t *testing.T) {
			err := store.WithTx(context.Background(), func(tx storage.Store) error {
				bound := svc.InTransaction(tx)
				request := c
				switch arm {
				case "skip":
					request.SkipAudit = true
				case "missing_store":
					bound.deps.Audit.StatusLog = nil
				case "unbound_policy":
					bound.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
						t.Fatal("root policy called")
						return nil
					}
				case "nil_factory":
					bound.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return nil }
					bound.updatePolicyFactory = func(storage.Store) PreconditionEvaluator { return nil }
				}
				_, err := bound.TransitionTask(context.Background(), task.ID, request)
				return err
			})
			if err == nil {
				t.Fatalf("%s accepted", arm)
			}
			b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
		})
	}
}

func TestRequireAudit_TransactionPolicyAndDefinitionsUseTransaction(t *testing.T) {
	svc, store, task := b4ServiceFixture(t)
	svc.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
		t.Fatal("root evaluator used in transaction")
		return nil
	}
	calls := 0
	svc.updatePolicyFactory = func(tx storage.Store) PreconditionEvaluator {
		return func(ctx context.Context, row *model.Task, _, _ model.TaskStatus) error {
			calls++
			_, err := tx.GetTask(ctx, row.ID)
			return err
		}
	}
	svc.workflowDefinitions = NewWorkflowProcessDefinitionLookup(store, "")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := store.WithTx(ctx, func(tx storage.Store) error {
		bound, err := svc.InTransaction(tx).requiredAuditTransaction()
		if err != nil {
			return err
		}
		if _, err := bound.workflowDefinitions.ProcessDefinitionForTask(ctx, task); err != nil {
			return err
		}
		_, err = bound.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, RequireAudit: true, ChangedBy: "reviewer"})
		return err
	})
	if err != nil || calls != 1 {
		t.Fatalf("transaction binding: %v calls=%d", err, calls)
	}
	history := b4ServiceHistory(t, store, task.ID)
	if len(history) != 1 || history[0].ChangedBy != "reviewer" {
		t.Fatalf("mandatory history: %+v", history)
	}
}

// RequireAudit contributes conflict rows for the typed transition entry point;
// every arm exercises the same private CAS path as the other B4 rows.
func TestB4TaskMutationConflict_RequireAudit(t *testing.T) {
	for _, arm := range []string{"stale_at_entry", "intervening_after_snapshot", "force_intervening", "fresh_positive_control"} {
		t.Run(arm, func(t *testing.T) {
			svc, store, task := b4ServiceFixture(t)
			before := b4ServiceHistory(t, store, task.ID)
			err := store.WithTx(context.Background(), func(tx storage.Store) error {
				expected := task.UpdatedAt
				if arm == "stale_at_entry" {
					expected = expected.Add(-time.Second)
				}
				bound := svc.InTransaction(tx)
				intervene := func(ctx context.Context, row *model.Task) error {
					marker := "concurrency winner"
					_, err := tx.UpdateTask(ctx, row.ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
					return err
				}
				if arm == "intervening_after_snapshot" {
					bound.updatePolicyFactory = func(storage.Store) PreconditionEvaluator {
						return func(ctx context.Context, row *model.Task, _, _ model.TaskStatus) error { return intervene(ctx, row) }
					}
				}
				if arm == "force_intervening" {
					race := &requiredAuditSnapshotRace{Store: tx, lifecycle: tx.(storage.TaskLifecycleStore), intervene: intervene}
					bound = svc.InTransaction(race)
				}
				_, err := bound.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, RequireAudit: true, Force: arm == "force_intervening", ExpectedUpdatedAt: &expected})
				return err
			})
			if arm == "fresh_positive_control" {
				if err != nil || b4ServiceGet(t, store, task.ID).Status != model.TaskStatusNeedsDesign || len(b4ServiceHistory(t, store, task.ID)) != 1 {
					t.Fatalf("fresh required audit: %v", err)
				}
			} else {
				if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("required audit lost CAS conflict: %v", err)
				}
				b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
				if !reflect.DeepEqual(before, b4ServiceHistory(t, store, task.ID)) {
					t.Fatal("conflict wrote history")
				}
			}
		})
	}
}

type requiredAuditSnapshotRace struct {
	storage.Store
	lifecycle storage.TaskLifecycleStore
	intervene func(context.Context, *model.Task) error
}

func (s *requiredAuditSnapshotRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.Store.GetTask(ctx, id)
	if err == nil {
		err = s.intervene(ctx, row)
	}
	return row, err
}

func (s *requiredAuditSnapshotRace) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	return s.lifecycle.UpdateTaskLifecycle(ctx, id, p)
}

func TestRequireAudit_DesignClearRetainsRecordedActorAndReason(t *testing.T) {
	svc, store, task := b4ServiceFixture(t)
	var err error
	task, err = svc.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, SkipAudit: true})
	if err != nil {
		t.Fatal(err)
	}
	err = store.WithTx(context.Background(), func(tx storage.Store) error {
		_, err := svc.InTransaction(tx).TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, RequireAudit: true, ChangedBy: "ordinary actor", DesignClear: &TaskDesignClear{Actor: "clear actor", Reason: "simple task"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := b4ServiceHistory(t, store, task.ID)
	if len(rows) != 1 || rows[0].ChangedBy != "clear actor" || rows[0].Reason != taskaudit.DesignClearReasonPrefix+"simple task" {
		t.Fatalf("required audit lost design-clear semantics: %+v", rows)
	}
}

type requiredAuditCounter struct {
	storage.StatusLogStore
	calls *int
}

func (s *requiredAuditCounter) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	*s.calls++
	return s.StatusLogStore.CreateStatusTransition(ctx, p)
}

func TestRequireAudit_TypedNilWorkflowDefinitionRefusesBinding(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Errorf("typed-nil workflow lookup panicked: %v", recovered)
		}
	}()
	svc, store, task := b4ServiceFixture(t)
	var lookup *WorkflowProcessDefinitionLookup
	if lookup.InTransaction(store) != nil {
		t.Fatal("nil receiver must return nil lookup")
	}
	svc.workflowDefinitions = lookup
	err := store.WithTx(context.Background(), func(tx storage.Store) error {
		bound := svc.InTransaction(tx)
		_, err := bound.requiredAuditTransaction()
		return err
	})
	if !errors.Is(err, model.ErrServiceUnavailable) || !strings.Contains(err.Error(), "required_audit_definition_binding_required") {
		t.Fatalf("typed-nil binding must refuse: %v", err)
	}
	b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
}
