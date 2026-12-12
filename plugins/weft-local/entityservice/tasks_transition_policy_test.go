package entityservice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

func entityTransitionHistory(t *testing.T, s *sqlite.SQLiteStore, id string) []model.StatusTransition {
	t.Helper()
	rows, err := s.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func requireUnchangedEntityHistory(t *testing.T, s *sqlite.SQLiteStore, id string, before []model.StatusTransition) {
	t.Helper()
	if after := entityTransitionHistory(t, s, id); !reflect.DeepEqual(after, before) {
		t.Fatalf("history changed: before=%+v after=%+v", before, after)
	}
}

func requireEntityInvalid(t *testing.T, err error, fragments ...string) {
	t.Helper()
	if !errors.Is(err, apperrors.ErrInvalid) {
		t.Fatalf("want invalid transition, got %v", err)
	}
	for _, fragment := range fragments {
		if !strings.Contains(err.Error(), fragment) {
			t.Errorf("invalid transition %q missing %q", err, fragment)
		}
	}
}

func markEntityNeedsDesign(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	svc := service.NewTaskService(service.DepsFromFullStore(s))
	_, err := svc.TransitionTask(t.Context(), id, service.TaskTransitionCommand{
		Status: model.TaskStatusNeedsDesign, Force: true, Reason: "setup",
	})
	if err != nil {
		t.Fatal(err)
	}
	return b4EntityGet(t, s, id)
}

func TestEntityTransitionClaimFirst(t *testing.T) {
	for _, tc := range []struct {
		name   string
		actor  string
		extras map[string]any
	}{
		{name: "actor_only", actor: "actor"},
		{name: "agent_only", extras: map[string]any{"agent_id": "agent"}},
		{name: "conflicting_identity", actor: "actor", extras: map[string]any{"agent_id": "agent", "changed_by": "auditor"}},
		{name: "forced", actor: "actor", extras: map[string]any{"force": true}},
		{name: "forced_claimed_by", actor: "actor", extras: map[string]any{"force": true, "claimed_by": "actor"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, s, task := b4EntityFixture(t)
			before := b4EntityGet(t, s, task.ID)
			history := entityTransitionHistory(t, s, task.ID)
			_, err := p.Transition(t.Context(), entity.LifecycleOp{
				Ref: entity.Ref{Kind: KindTask, ID: task.ID}, Stage: "in_progress", ActorID: tc.actor, Extras: tc.extras,
			})
			requireEntityInvalid(t, err, "claim first")
			b4EntitySame(t, before, b4EntityGet(t, s, task.ID))
			requireUnchangedEntityHistory(t, s, task.ID, history)
		})
	}
}

func TestEntityNeedsDesignEntryGuidance(t *testing.T) {
	for _, tc := range []struct {
		name    string
		blocked bool
		clear   bool
	}{
		{name: "without_blocker"},
		{name: "with_blocker", blocked: true},
		{name: "clear_on_wrong_edge", blocked: true, clear: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, s, task := b4EntityFixture(t)
			ctx := t.Context()
			before := markEntityNeedsDesign(t, s, task.ID)
			fragments := []string{"claim first"}
			if tc.blocked {
				blocker, err := s.CreateTask(ctx, model.CreateTask{ProjectID: task.ProjectID, Title: "prerequisite"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.CreateTaskDependency(ctx, model.CreateTaskDependency{TaskID: task.ID, DependsOnTaskID: blocker.ID}); err != nil {
					t.Fatal(err)
				}
				fragments = append(fragments, blocker.ID, "Complete the blocking tasks or remove dependencies")
			}
			op := entity.LifecycleOp{Ref: entity.Ref{Kind: KindTask, ID: task.ID}, Stage: "in_progress", ActorID: "actor"}
			if tc.clear {
				op.Extras = map[string]any{"design_cleared_by": "operator", "design_cleared_reason": "scope"}
				fragments = append(fragments, "audited design clear returns the task to todo")
			} else {
				fragments = append(fragments, "design_cleared_by and design_cleared_reason")
			}
			history := entityTransitionHistory(t, s, task.ID)
			_, err := p.Transition(ctx, op)
			requireEntityInvalid(t, err, fragments...)
			b4EntitySame(t, before, b4EntityGet(t, s, task.ID))
			requireUnchangedEntityHistory(t, s, task.ID, history)
		})
	}
}

func TestEntityTransitionAfterPublicClaim(t *testing.T) {
	for _, tc := range []struct {
		name      string
		actor     string
		extras    map[string]any
		wantOwner string
		refused   bool
	}{
		{name: "actor_id", actor: "actor", wantOwner: "actor"},
		{name: "agent_id", extras: map[string]any{"agent_id": "agent"}, wantOwner: "agent"},
		{name: "agent_id_priority", actor: "actor", extras: map[string]any{"agent_id": "agent"}, wantOwner: "agent"},
		{name: "bound_policy", actor: "actor", wantOwner: "actor", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, s, task := b4EntityFixture(t)
			ctx := t.Context()
			active := "in_progress"
			if _, err := s.UpdateRelease(ctx, task.ReleaseID, model.UpdateRelease{Status: &active}); err != nil {
				t.Fatal(err)
			}
			ref := entity.Ref{Kind: KindTask, ID: task.ID}
			if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "claimed", ActorID: tc.actor, Extras: tc.extras}); err != nil {
				t.Fatal(err)
			}
			before := b4EntityGet(t, s, task.ID)
			if before.Status != model.TaskStatusClaimed || before.ClaimedBy != tc.wantOwner || before.ClaimedAt == nil {
				t.Fatalf("public claim = %+v, want owner %q and claim time", before, tc.wantOwner)
			}
			const refusal = "bound policy rejected work entry"
			if tc.refused {
				p = NewProvider(Services{Tasks: service.NewTaskService(service.DepsFromFullStore(s),
					service.WithPreconditionEvaluator(func(_ context.Context, _ *model.Task, from, to model.TaskStatus) error {
						if from != model.TaskStatusClaimed || to != model.TaskStatusInProgress {
							t.Fatalf("unexpected policy edge %s -> %s", from, to)
						}
						return fmt.Errorf("%s: %w", refusal, model.ErrForbidden)
					}))})
			}
			history := entityTransitionHistory(t, s, task.ID)
			_, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "in_progress", ActorID: "audit-actor"})
			after := b4EntityGet(t, s, task.ID)
			if tc.refused {
				if !errors.Is(err, apperrors.ErrForbidden) || !strings.Contains(err.Error(), refusal) {
					t.Fatalf("want bound policy refusal, got %v", err)
				}
				b4EntitySame(t, before, after)
				requireUnchangedEntityHistory(t, s, task.ID, history)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != model.TaskStatusInProgress || after.ClaimedBy != before.ClaimedBy || after.ClaimedAt == nil || !after.ClaimedAt.Equal(*before.ClaimedAt) {
				t.Fatalf("work entry did not preserve claim: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestEntityTransitionDesignClear(t *testing.T) {
	for _, tc := range []struct {
		name   string
		extras map[string]any
		accept bool
	}{
		{name: "complete_pair", extras: map[string]any{"design_cleared_by": " operator ", "design_cleared_reason": " revised scope "}, accept: true},
		{name: "absent"},
		{name: "actor_only", extras: map[string]any{"design_cleared_by": "operator"}},
		{name: "reason_only", extras: map[string]any{"design_cleared_reason": "revised scope"}},
		{name: "whitespace_only", extras: map[string]any{"design_cleared_by": " ", "design_cleared_reason": "\t"}},
		{name: "wrong_types", extras: map[string]any{"design_cleared_by": true, "design_cleared_reason": 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, s, task := b4EntityFixture(t)
			before := markEntityNeedsDesign(t, s, task.ID)
			history := entityTransitionHistory(t, s, task.ID)
			_, err := p.Transition(t.Context(), entity.LifecycleOp{
				Ref: entity.Ref{Kind: KindTask, ID: task.ID}, Stage: "todo", ActorID: "transition-actor", Reason: "transition reason", Extras: tc.extras,
			})
			after := b4EntityGet(t, s, task.ID)
			if !tc.accept {
				requireEntityInvalid(t, err, "design_cleared_by and design_cleared_reason")
				b4EntitySame(t, before, after)
				requireUnchangedEntityHistory(t, s, task.ID, history)
				return
			}
			if err != nil {
				t.Fatalf("complete design clear refused: %v", err)
			}
			if after.Status != model.TaskStatusTodo {
				t.Fatalf("cleared status = %q, want todo", after.Status)
			}
			rows := entityTransitionHistory(t, s, task.ID)
			if len(rows) != len(history)+1 || !reflect.DeepEqual(rows[:len(history)], history) {
				t.Fatalf("want one new design-clear history row, before=%+v after=%+v", history, rows)
			}
			edge := rows[len(history)]
			if edge.TaskID != task.ID || edge.FromStatus != "needs_design" || edge.ToStatus != "todo" ||
				edge.ChangedBy != "operator" || edge.Reason != taskaudit.DesignClearReasonPrefix+"revised scope" {
				t.Fatalf("unexpected design-clear history: %+v", edge)
			}
		})
	}
}

type failingEntityClearAudit struct {
	*sqlite.SQLiteStore
	err     error
	compete bool
	post    *model.Task
	winner  *model.Task
}

func (s *failingEntityClearAudit) CreateStatusTransition(ctx context.Context, edge model.CreateStatusTransition) (*model.StatusTransition, error) {
	var err error
	s.post, err = s.GetTask(ctx, edge.TaskID)
	if err != nil {
		return nil, err
	}
	if s.compete {
		description := "competing write"
		s.winner, err = s.UpdateTask(ctx, edge.TaskID, model.UpdateTaskData{Description: &description, ExpectedUpdatedAt: &s.post.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return nil, s.err
}

func TestEntityTransitionDesignClearAuditFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		compete bool
	}{
		{name: "compensates"},
		{name: "preserves_competing_write", compete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, s, task := b4EntityFixture(t)
			before := markEntityNeedsDesign(t, s, task.ID)
			history := entityTransitionHistory(t, s, task.ID)
			auditErr := errors.New("injected design-clear audit failure")
			audit := &failingEntityClearAudit{SQLiteStore: s, err: auditErr, compete: tc.compete}
			deps := service.DepsFromFullStore(s)
			deps.Audit.StatusLog = audit
			p := NewProvider(Services{Tasks: service.NewTaskService(deps)})
			_, err := p.Transition(t.Context(), entity.LifecycleOp{
				Ref: entity.Ref{Kind: KindTask, ID: task.ID}, Stage: "todo",
				Extras: map[string]any{"design_cleared_by": "operator", "design_cleared_reason": "revised scope"},
			})
			if audit.post == nil || audit.post.Status != model.TaskStatusTodo {
				t.Fatalf("audit fallback did not observe the written todo status: post=%+v err=%v", audit.post, err)
			}
			after := b4EntityGet(t, s, task.ID)
			if tc.compete {
				if !errors.Is(err, apperrors.ErrConflict) || !strings.Contains(err.Error(), "rollback to needs_design also failed") || !strings.Contains(err.Error(), auditErr.Error()) {
					t.Fatalf("want audit and rollback failure, got %v", err)
				}
				if audit.winner == nil {
					t.Fatal("competing write did not commit")
				}
				b4EntitySame(t, audit.winner, after)
			} else {
				if !errors.Is(err, auditErr) || !strings.Contains(err.Error(), "transition rolled back to needs_design") {
					t.Fatalf("want audit error and compensation, got %v", err)
				}
				if !after.UpdatedAt.After(audit.post.UpdatedAt) {
					t.Fatalf("compensation did not advance version: post=%s restored=%s", audit.post.UpdatedAt, after.UpdatedAt)
				}
				before.UpdatedAt = after.UpdatedAt
				b4EntitySame(t, before, after)
			}
			requireUnchangedEntityHistory(t, s, task.ID, history)
		})
	}
}
