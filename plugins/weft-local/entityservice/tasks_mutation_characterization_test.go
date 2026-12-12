package entityservice

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func b4EntityFixture(t *testing.T) (*Provider, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p, s := newTestProvider(t)
	ctx := context.Background()
	project := seedProject(t, s)
	epic, err := s.CreateEpic(ctx, model.CreateEpic{ProjectID: project, Name: "B4 epic"})
	if err != nil {
		t.Fatal(err)
	}
	journey, err := s.CreateJourney(ctx, model.CreateJourney{EpicID: epic.ID, Name: "B4 journey"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.CreateRelease(ctx, model.CreateRelease{ProjectID: project, Name: "B4 release"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project, EpicID: epic.ID, JourneyID: journey.ID, ReleaseID: release.ID, Title: "original", Description: "description", AcceptanceCriteria: "criteria", Priority: "medium", AssignedTo: "durable-owner", EstimatedHours: 3})
	if err != nil {
		t.Fatal(err)
	}
	return p, s, task
}
func b4EntityGet(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	row, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func b4EntityFields(t *testing.T, row *model.Task) map[string]any {
	t.Helper()
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
func b4EntitySame(t *testing.T, a, b *model.Task) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("row changed: before=%+v after=%+v", a, b)
	}
}

func TestB4Characterization_EntityTaskData(t *testing.T) {
	for _, field := range []string{"title", "description", "acceptance_criteria", "priority", "assigned_to", "epic_id", "journey_id", "release_id", "estimated_hours"} {
		for _, shape := range []string{"omitted", "null", "clear", "value", "wrong_type"} {
			t.Run(field+"/"+shape, func(t *testing.T) {
				p, s, before := b4EntityFixture(t)
				data := map[string]any{}
				value := any("replacement")
				if field == "priority" {
					value = "high"
				}
				if field == "estimated_hours" {
					value = float64(8)
				}
				switch field {
				case "epic_id":
					replacement, err := s.CreateEpic(context.Background(), model.CreateEpic{ProjectID: before.ProjectID, Name: "replacement epic"})
					if err != nil {
						t.Fatal(err)
					}
					value = replacement.ID
				case "journey_id":
					replacement, err := s.CreateJourney(context.Background(), model.CreateJourney{EpicID: before.EpicID, Name: "replacement journey"})
					if err != nil {
						t.Fatal(err)
					}
					value = replacement.ID
				case "release_id":
					replacement, err := s.CreateRelease(context.Background(), model.CreateRelease{ProjectID: before.ProjectID, Name: "replacement release"})
					if err != nil {
						t.Fatal(err)
					}
					value = replacement.ID
				}
				switch shape {
				case "null":
					data[field] = nil
				case "clear":
					if field == "estimated_hours" {
						data[field] = float64(0)
					} else {
						data[field] = ""
					}
				case "value":
					data[field] = value
				case "wrong_type":
					data[field] = true
				}
				_, err := p.Update(context.Background(), entity.UpdateOp{Ref: entity.Ref{Kind: KindTask, ID: before.ID}, Data: data})
				after := b4EntityGet(t, s, before.ID)
				if shape == "wrong_type" || (field == "priority" && (shape == "null" || shape == "clear")) {
					if !errors.Is(err, apperrors.ErrInvalid) {
						t.Fatalf("invalid payload: %v", err)
					}
					b4EntitySame(t, before, after)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				want := b4EntityFields(t, before)
				got := b4EntityFields(t, after)
				want["updated_at"] = got["updated_at"]
				if shape == "value" {
					want[field] = value
				}
				if shape == "clear" {
					want[field] = data[field]
				}
				if shape == "null" && field != "estimated_hours" {
					want[field] = ""
				}
				if !reflect.DeepEqual(want, got) {
					t.Fatalf("field semantics: want=%v got=%v", want, got)
				}
			})
		}
	}
	t.Run("stale_if_match", func(t *testing.T) {
		p, s, before := b4EntityFixture(t)
		ref := entity.Ref{Kind: KindTask, ID: before.ID}
		record, err := p.Get(context.Background(), entity.GetOp{Ref: ref})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Update(context.Background(), entity.UpdateOp{Ref: ref, Data: map[string]any{"description": "winner"}, IfMatchVersion: record.Version}); err != nil {
			t.Fatal(err)
		}
		winner := b4EntityGet(t, s, before.ID)
		_, err = p.Update(context.Background(), entity.UpdateOp{Ref: ref, Data: map[string]any{"title": "loser"}, IfMatchVersion: record.Version})
		if !errors.Is(err, apperrors.ErrConflict) {
			t.Fatalf("stale token: %v", err)
		}
		b4EntitySame(t, winner, b4EntityGet(t, s, before.ID))
	})
}

type b4EntityRaceStore struct {
	*sqlite.SQLiteStore
	armed  bool
	winner *model.Task
}

func (s *b4EntityRaceStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.armed {
		s.armed = false
		marker := "intervening entity winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}

func TestB4Characterization_EntityTaskTransitions(t *testing.T) {
	t.Run("specialized_claim_release_complete", func(t *testing.T) {
		p, s, task := b4EntityFixture(t)
		ctx := context.Background()
		active := "in_progress"
		if _, err := s.UpdateRelease(ctx, task.ReleaseID, model.UpdateRelease{Status: &active}); err != nil {
			t.Fatal(err)
		}

		ref := entity.Ref{Kind: KindTask, ID: task.ID}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "claimed", ActorID: "owner", Extras: map[string]any{"force": true}}); err != nil {
			t.Fatal(err)
		}
		claimed := b4EntityGet(t, s, task.ID)
		if claimed.ClaimedBy != "owner" || claimed.AssignedTo != "owner" || claimed.ClaimedAt == nil {
			t.Fatalf("claim=%+v", claimed)
		}
		for _, stage := range []string{"todo", "completed"} {
			_, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: entity.LifecycleStage(stage), ActorID: "foreign", Extras: map[string]any{"force": true}})
			if !errors.Is(err, apperrors.ErrForbidden) {
				t.Fatalf("%s force bypassed owner: %v", stage, err)
			}
			b4EntitySame(t, claimed, b4EntityGet(t, s, task.ID))
		}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "todo", ActorID: "ignored", Extras: map[string]any{"agent_id": "owner"}, Reason: "release"}); err != nil {
			t.Fatal(err)
		}
		released := b4EntityGet(t, s, task.ID)
		if released.ClaimedBy != "" || released.ClaimedAt != nil || released.AssignedTo != "owner" || released.Status != model.TaskStatusTodo {
			t.Fatalf("release=%+v", released)
		}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "claimed", ActorID: "owner"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "in_progress"}); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "completed", ActorID: "owner", Reason: "exact completion"}); err != nil {
			t.Fatal(err)
		}
		done := b4EntityGet(t, s, task.ID)
		if done.CompletedAt == nil || done.ClaimedBy != "" || done.ClaimedAt != nil || done.AssignedTo != "owner" {
			t.Fatalf("complete=%+v", done)
		}
		history, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		last := history[len(history)-1]
		if last.ToStatus != "completed" || last.ChangedBy != "owner" || last.Reason != "exact completion" {
			t.Fatalf("history=%+v", history)
		}
	})
	t.Run("generic_force_actor_and_version_conflict", func(t *testing.T) {
		p, s, task := b4EntityFixture(t)
		ctx := context.Background()
		ref := entity.Ref{Kind: KindTask, ID: task.ID}
		stale, err := p.Get(ctx, entity.GetOp{Ref: ref})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Update(ctx, entity.UpdateOp{Ref: ref, Data: map[string]any{"title": "winner"}}); err != nil {
			t.Fatal(err)
		}
		// A stale IfMatchVersion is an OCC mismatch, not an ignorable hint:
		// the generic transition must refuse and leave row and history alone.
		_, err = p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "escalated", ActorID: "actor", Extras: map[string]any{"force": true, "changed_by": "auditor"}, Reason: "generic", IfMatchVersion: stale.Version})
		if !errors.Is(err, apperrors.ErrConflict) {
			t.Fatalf("stale generic version: %v", err)
		}
		after := b4EntityGet(t, s, task.ID)
		if after.Status != model.TaskStatusTodo || after.Title != "winner" {
			t.Fatalf("stale transition mutated=%+v", after)
		}
		history, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(history) != 0 {
			t.Fatalf("stale transition audited=%+v", history)
		}
		// Matching-version control: the same transition commits and audits.
		current, err := p.Get(ctx, entity.GetOp{Ref: ref})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "escalated", ActorID: "actor", Extras: map[string]any{"force": true, "changed_by": "auditor"}, Reason: "generic", IfMatchVersion: current.Version}); err != nil {
			t.Fatalf("matching generic version: %v", err)
		}
		after = b4EntityGet(t, s, task.ID)
		if after.Status != model.TaskStatusEscalated || after.Title != "winner" {
			t.Fatalf("matching transition=%+v", after)
		}
		history, err = s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		if len(history) != 1 || history[0].ChangedBy != "auditor" || history[0].Reason != "generic" {
			t.Fatalf("actor audit=%+v", history)
		}
	})
	t.Run("no_generic_claimant_and_audited_design_clear", func(t *testing.T) {
		p, s, task := b4EntityFixture(t)
		ctx := context.Background()
		ref := entity.Ref{Kind: KindTask, ID: task.ID}
		_, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "in_progress", ActorID: "owner", Extras: map[string]any{"force": true, "claimed_by": "owner"}})
		if !errors.Is(err, apperrors.ErrInvalid) {
			t.Fatalf("generic synthesized claimant: %v", err)
		}
		b4EntitySame(t, task, b4EntityGet(t, s, task.ID))
		status := model.TaskStatusNeedsDesign
		svc := service.NewTaskService(service.DepsFromFullStore(s))
		_, err = svc.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: status, Reason: "setup", Force: true})
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "todo", ActorID: "owner", Extras: map[string]any{"design_cleared_by": "operator", "design_cleared_reason": "scope"}})
		if err != nil {
			t.Fatalf("generic refused audited design clear: %v", err)
		}
		if after := b4EntityGet(t, s, task.ID); after.Status != model.TaskStatusTodo {
			t.Fatalf("design clear status = %q, want todo", after.Status)
		}
	})
	for _, operation := range []string{"update", "transition"} {
		t.Run(operation+"/intervening_snapshot", func(t *testing.T) {
			_, s, task := b4EntityFixture(t)
			wrap := &b4EntityRaceStore{SQLiteStore: s}
			p := NewProvider(Services{Tasks: service.NewTaskService(service.DepsFromFullStore(wrap))})
			ref := entity.Ref{Kind: KindTask, ID: task.ID}
			wrap.armed = true
			var err error
			if operation == "update" {
				_, err = p.Update(context.Background(), entity.UpdateOp{Ref: ref, Data: map[string]any{"title": "loser"}})
			} else {
				_, err = p.Transition(context.Background(), entity.LifecycleOp{Ref: ref, Stage: "blocked", Extras: map[string]any{"force": true}})
			}
			if !errors.Is(err, apperrors.ErrConflict) || wrap.winner == nil {
				t.Fatalf("err=%v winner=%+v", err, wrap.winner)
			}
			b4EntitySame(t, wrap.winner, b4EntityGet(t, s, task.ID))
			history, e := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: task.ID})
			if e != nil || len(history) != 0 {
				t.Fatalf("history=%+v err=%v", history, e)
			}
		})
	}
}

func TestEntityTaskWSJFCreatePatchClear(t *testing.T) {
	p, store, fixture := b4EntityFixture(t)
	ctx := context.Background()
	data := map[string]any{
		"project_id": fixture.ProjectID, "title": "scored task",
		"wsjf_user_value": 2, "wsjf_time_criticality": 3, "wsjf_risk_reduction": 4,
		"wsjf_job_size": 8, "agent_id": "planner",
	}
	created, err := p.Create(ctx, entity.CreateOp{Kind: KindTask, Data: data})
	if err != nil || created.Data["wsjf"] != "1.13" || created.Data["wsjf_scored_by"] != "planner" {
		t.Fatalf("scored create: data=%v err=%v", created.Data, err)
	}
	before := b4EntityGet(t, store, created.Ref.ID)
	update := func(fields map[string]any) (entity.Record, error) {
		return p.Update(ctx, entity.UpdateOp{Ref: created.Ref, Data: fields})
	}
	for _, invalid := range []any{0, 11, 2.5, nil, "3", true, json.Number("2.00000000000000001")} {
		_, err := update(map[string]any{"wsjf_user_value": invalid, "agent_id": "other"})
		if !errors.Is(err, entity.ErrInvalid) {
			t.Errorf("invalid factor %#v returned %v", invalid, err)
		}
		b4EntitySame(t, before, b4EntityGet(t, store, before.ID))
	}
	changed, err := update(map[string]any{"wsjf_user_value": 9, "agent_id": " other "})
	if err != nil || changed.Data["wsjf"] != "2.00" || changed.Data["wsjf_scored_by"] != "other" {
		t.Fatalf("partial patch: data=%v err=%v", changed.Data, err)
	}
	scored := b4EntityGet(t, store, before.ID)
	if !scored.ScoredAt.After(before.ScoredAt) || scored.JobSize != 8 || scored.RiskReduction != 4 || scored.TimeCriticality != 3 {
		t.Fatalf("patch failed to preserve factors and restamp: %+v", scored.TaskWSJF)
	}
	unrelated, err := update(map[string]any{"title": "renamed"})
	if err != nil || unrelated.Data["wsjf_scored_at"] != changed.Data["wsjf_scored_at"] || unrelated.Data["wsjf_scored_by"] != "other" {
		t.Fatalf("unrelated patch: data=%v err=%v", unrelated.Data, err)
	}
	for range 2 {
		clear, err := update(map[string]any{"clear_wsjf": true})
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"wsjf", "wsjf_user_value", "wsjf_time_criticality", "wsjf_risk_reduction", "wsjf_job_size", "wsjf_scored_by", "wsjf_scored_at"} {
			if _, ok := clear.Data[key]; ok {
				t.Errorf("clear left %s: %v", key, clear.Data)
			}
		}
	}
	if _, err := update(map[string]any{"wsjf_user_value": 9, "agent_id": "planner"}); !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("partial initial score was accepted: %v", err)
	}
}
