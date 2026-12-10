package service

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

func b5ServiceCommand(status model.TaskStatus) TaskUpdateCommand {
	title, description := "B5 title", "B5 description"
	return TaskUpdateCommand{Fields: TaskDataFields{Title: &title, Description: &description}, Status: &status, ChangedBy: "operator", Reason: "combined"}
}
func b5ServiceAuditTrigger(t *testing.T, s *sqlite.SQLiteStore) {
	t.Helper()
	if _, err := s.DB().Exec(`CREATE TRIGGER b5_fail_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B5 audit insert rejected'); END`); err != nil {
		t.Fatal(err)
	}
}
func b5ServiceNeedsDesign(t *testing.T, s *sqlite.SQLiteStore, before *model.Task) *model.Task {
	t.Helper()
	got, err := s.UpdateTaskLifecycle(context.Background(), before.ID, statusOnlyLifecyclePatch(model.TaskStatusNeedsDesign, before.UpdatedAt))
	if err != nil {
		t.Fatal(err)
	}
	return got
}
func b5ServiceSession(t *testing.T, s *sqlite.SQLiteStore, id string) *model.WorkSession {
	t.Helper()
	agent, err := s.GetOrCreateAgent(context.Background(), "B5 session owner")
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.BeginWorkSession(context.Background(), model.BeginWorkSession{AgentID: agent.ID, TaskID: id, RepoRoot: t.TempDir(), ExecutionSource: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	return session
}
func b5ServiceSessionSame(t *testing.T, s *sqlite.SQLiteStore, before *model.WorkSession) {
	t.Helper()
	after, err := s.GetWorkSession(context.Background(), before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("session changed: before=%+v after=%+v", before, after)
	}
}
func TestB5UpdateAndTransition_Refused(t *testing.T) {
	for _, name := range []string{"illegal_edge", "invalid_status", "claim_invariant", "evaluator", "clear_pair", "clear_target", "priority"} {
		t.Run(name, func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			session := b5ServiceSession(t, s, before.ID)
			c := b5ServiceCommand(model.TaskStatusCompleted)
			want := model.ErrInvalid
			switch name {
			case "invalid_status":
				*c.Status = "nonexistent"
				c.Force = true
			case "claim_invariant":
				*c.Status = model.TaskStatusInProgress
				c.Force = true
			case "evaluator":
				*c.Status = model.TaskStatusNeedsDesign
				want = model.ErrForbidden
				svc.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return want }
				svc.updatePolicyFactory = func(storage.Store) PreconditionEvaluator { return svc.precondEval }
			case "clear_pair", "clear_target":
				before = b5ServiceNeedsDesign(t, s, before)
				*c.Status = model.TaskStatusTodo
				c.DesignClear = &TaskDesignClear{Actor: "operator"}
				if name == "clear_target" {
					*c.Status = model.TaskStatusClaimed
					c.DesignClear.Reason = "scope"
				}
			case "priority":
				priority := "invalid"
				c.Fields.Priority = &priority
			}
			writes := 0
			svc.deps = DepsFromFullStore(&b5ServiceTxDecorator{Store: s, decorate: func(tx storage.Store) storage.Store {
				return &b5ServiceCASRace{Store: tx, TaskDataLifecycleStore: tx.(storage.TaskDataLifecycleStore), writes: &writes}
			}})
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if writes != 0 {
				t.Errorf("policy refusal attempted %d task writes", writes)
			}
			if !errors.Is(err, want) || got != nil {
				t.Fatalf("got=%+v err=%v want=%v", got, err, want)
			}
			b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
			b5ServiceSessionSame(t, s, session)
			if rows := b4ServiceHistory(t, s, before.ID); len(rows) != 0 {
				t.Fatalf("refusal history=%+v", rows)
			}
		})
	}
}
func TestB5UpdateAndTransition_AuditRollback(t *testing.T) {
	svc, s, before := b4ServiceFixture(t)
	before = prepareCheckedB5Task(t, svc, s, before.ID)
	initialHistory := len(b4ServiceHistory(t, s, before.ID))
	session := b5ServiceSession(t, s, before.ID)
	b5ServiceAuditTrigger(t, s)
	c := b5ServiceCommand(model.TaskStatusCompleted)
	c.Force = true
	got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
	// Independent assertions discriminate a swallowed INSERT failure and leaked state.
	if err == nil || !strings.Contains(err.Error(), "B5 audit insert rejected") {
		t.Errorf("want real audit INSERT failure, got %v", err)
	}
	if got != nil {
		t.Errorf("failed transaction returned success: %+v", got)
	}
	after := b4ServiceGet(t, s, before.ID)
	if !reflect.DeepEqual(before, after) {
		t.Errorf("audit rollback leaked task: before=%+v after=%+v", before, after)
	}
	b5ServiceSessionSame(t, s, session)
	if rows := b4ServiceHistory(t, s, before.ID); len(rows) != initialHistory {
		t.Errorf("rollback history=%+v", rows)
	}
	if _, err := s.DB().Exec(`DROP TRIGGER b5_fail_history`); err != nil {
		t.Fatal(err)
	}
	got, err = svc.UpdateAndTransition(context.Background(), before.ID, c)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != *c.Fields.Title || got.Description != *c.Fields.Description || got.Status != *c.Status || got.CompletedAt == nil {
		t.Fatalf("success=%+v", got)
	}
	b4ServiceSame(t, got, b4ServiceGet(t, s, before.ID))
	rows := b4ServiceHistory(t, s, before.ID)
	if len(rows) != initialHistory+1 || rows[initialHistory].ChangedBy != c.ChangedBy || rows[initialHistory].Reason != c.Reason {
		t.Fatalf("history=%+v", rows)
	}
	ended, err := s.GetWorkSession(context.Background(), session.ID)
	if err != nil || ended.Status != model.WorkSessionStatusEnded {
		t.Fatalf("session=%+v err=%v", ended, err)
	}
}
func TestB5UpdateAndTransition_DesignClear(t *testing.T) {
	for _, data := range []bool{false, true} {
		t.Run(map[bool]string{false: "status_only", true: "with_data"}[data], func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			before = b5ServiceNeedsDesign(t, s, before)
			c := b5ServiceCommand(model.TaskStatusTodo)
			c.DesignClear = &TaskDesignClear{Actor: " operator ", Reason: " scope "}
			if !data {
				c.Fields = TaskDataFields{}
			}
			b5ServiceAuditTrigger(t, s)
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if err == nil || !strings.Contains(err.Error(), "B5 audit insert rejected") || got != nil {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
			if _, err := s.DB().Exec(`DROP TRIGGER b5_fail_history`); err != nil {
				t.Fatal(err)
			}
			got, err = svc.UpdateAndTransition(context.Background(), before.ID, c)
			if err != nil || got.Status != model.TaskStatusTodo {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			rows := b4ServiceHistory(t, s, before.ID)
			if len(rows) != 1 || rows[0].ChangedBy != "operator" || rows[0].Reason != taskaudit.DesignClearReasonPrefix+"scope" {
				t.Fatalf("clear history=%+v", rows)
			}
		})
	}
}
func b5PresenceFields(before *model.Task) map[string]TaskDataFields {
	empty, medium, zero := "", "medium", float64(0)
	return map[string]TaskDataFields{
		"Title_empty": {Title: &empty}, "Description_empty": {Description: &empty}, "AcceptanceCriteria_empty": {AcceptanceCriteria: &empty},
		"Priority_equal": {Priority: &medium}, "AssignedTo_empty": {AssignedTo: &empty}, "LockedBy_empty": {LockedBy: &empty},
		"EpicID_empty": {EpicID: &empty}, "JourneyID_empty": {JourneyID: &empty}, "ReleaseID_empty": {ReleaseID: &empty}, "EstimatedHours_zero": {EstimatedHours: &zero},
		"Title_equal": {Title: &before.Title}, "status_only": {}, "metadata_only": {},
	}
}
func TestB5UpdateAndTransition_AuditPresence(t *testing.T) {
	_, _, base := b4ServiceFixture(t)
	for name := range b5PresenceFields(base) {
		t.Run(name, func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			b5ServiceAuditTrigger(t, s)
			c := b5ServiceCommand(model.TaskStatusBlocked)
			c.Force = true
			c.Fields = b5PresenceFields(before)[name]
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if name == "status_only" || name == "metadata_only" {
				if err != nil || got.Status != model.TaskStatusBlocked {
					t.Fatalf("best effort got=%+v err=%v", got, err)
				}
			} else {
				if err == nil || got != nil || !strings.Contains(err.Error(), "B5 audit insert rejected") {
					t.Fatalf("presence got=%+v err=%v", got, err)
				}
				b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
			}
			if rows := b4ServiceHistory(t, s, before.ID); len(rows) != 0 {
				t.Fatalf("failed INSERT history=%+v", rows)
			}
		})
	}
}
func TestB5UpdateAndTransition_SingleVersion(t *testing.T) {
	for _, name := range []string{"combined", "force", "status_only", "same_status", "data_only", "empty_intent"} {
		t.Run(name, func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			if name == "force" {
				before = prepareCheckedB5Task(t, svc, s, before.ID)
			}
			historyBefore := len(b4ServiceHistory(t, s, before.ID))
			if _, err := s.DB().Exec(`CREATE TABLE b5_updates(version TEXT); CREATE TRIGGER b5_count_updates AFTER UPDATE ON tasks BEGIN INSERT INTO b5_updates VALUES(NEW.updated_at); END`); err != nil {
				t.Fatal(err)
			}
			c := b5ServiceCommand(model.TaskStatusNeedsDesign)
			switch name {
			case "force":
				*c.Status = model.TaskStatusCompleted
				c.Force = true
			case "status_only":
				c.Fields = TaskDataFields{}
			case "same_status":
				*c.Status = before.Status
			case "data_only":
				c.Status = nil
			case "empty_intent":
				c.Status = nil
				c.Fields = TaskDataFields{}
			}
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if err != nil {
				t.Fatal(err)
			}
			var count int
			var version string
			if err := s.DB().QueryRow(`SELECT count(*),max(version) FROM b5_updates`).Scan(&count, &version); err != nil {
				t.Fatal(err)
			}
			if count != 1 || version != timefmt.Format(got.UpdatedAt) || got.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("updates=%d version=%s got=%+v", count, version, got)
			}
			b4ServiceSame(t, got, b4ServiceGet(t, s, before.ID))
			if c.Fields.Title != nil && (got.Title != *c.Fields.Title || got.Description != *c.Fields.Description) {
				t.Fatalf("data=%+v", got)
			}
			want := 0
			if c.Status != nil && *c.Status != before.Status {
				want = 1
			}
			if len(b4ServiceHistory(t, s, before.ID))-historyBefore != want {
				t.Fatalf("want history %d", want)
			}
		})
	}
}
func TestB5UpdateAndTransition_DataOnly(t *testing.T) {
	svc, s, before := b4ServiceFixture(t)
	empty, zero := "", float64(0)
	got, err := svc.UpdateAndTransition(context.Background(), before.ID, TaskUpdateCommand{Fields: TaskDataFields{Description: &empty, EstimatedHours: &zero}})
	if err != nil || got.Description != "" || got.EstimatedHours != 0 || got.Title != before.Title || got.Status != before.Status {
		t.Fatalf("got=%+v err=%v", got, err)
	}
	bad := "invalid"
	_, err = svc.UpdateAndTransition(context.Background(), before.ID, TaskUpdateCommand{Fields: TaskDataFields{Priority: &bad}})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatal(err)
	}
	b4ServiceSame(t, got, b4ServiceGet(t, s, before.ID))
	if len(b4ServiceHistory(t, s, before.ID)) != 0 {
		t.Fatal("data-only wrote history")
	}
}

type b5ServiceTxDecorator struct {
	storage.Store
	decorate func(storage.Store) storage.Store
}

func (s *b5ServiceTxDecorator) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error { return fn(s.decorate(tx)) })
}

type b5ServiceCASRace struct {
	storage.Store
	storage.TaskDataLifecycleStore
	old       *model.Task
	intervene bool
	writes    *int
}

func (s *b5ServiceCASRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	if s.old != nil && s.old.ID == id {
		row := *s.old
		s.old = nil
		return &row, nil
	}
	return s.Store.GetTask(ctx, id)
}
func (s *b5ServiceCASRace) UpdateTaskDataAndLifecycle(ctx context.Context, id string, data model.UpdateTaskData, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	if s.writes != nil {
		*s.writes++
	}
	if s.intervene {
		s.intervene = false
		marker := "transactional intervention"
		if _, err := s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: p.ExpectedUpdatedAt()}); err != nil {
			return nil, err
		}
	}
	return s.TaskDataLifecycleStore.UpdateTaskDataAndLifecycle(ctx, id, data, p)
}
func TestB5UpdateAndTransition_Conflict(t *testing.T) {
	for _, name := range []string{"stale_at_entry", "committed_winner_snapshot", "transactional_after_policy", "force_after_policy", "fresh"} {
		t.Run(name, func(t *testing.T) {
			_, s, before := b4ServiceFixture(t)
			expected := before
			decorate := func(tx storage.Store) storage.Store { return tx }
			if name == "stale_at_entry" || name == "committed_winner_snapshot" {
				winner := "committed winner"
				var err error
				expected, err = s.UpdateTask(context.Background(), before.ID, model.UpdateTaskData{Description: &winner, ExpectedUpdatedAt: &before.UpdatedAt})
				if err != nil {
					t.Fatal(err)
				}
			}
			if name == "committed_winner_snapshot" {
				decorate = func(tx storage.Store) storage.Store {
					return &b5ServiceCASRace{Store: tx, TaskDataLifecycleStore: tx.(storage.TaskDataLifecycleStore), old: before}
				}
			}
			if strings.Contains(name, "after_policy") {
				decorate = func(tx storage.Store) storage.Store {
					return &b5ServiceCASRace{Store: tx, TaskDataLifecycleStore: tx.(storage.TaskDataLifecycleStore), intervene: true}
				}
			}
			wrapper := &b5ServiceTxDecorator{Store: s, decorate: decorate}
			svc := NewTaskService(DepsFromFullStore(wrapper))
			c := b5ServiceCommand(model.TaskStatusNeedsDesign)
			if name == "stale_at_entry" {
				c.ExpectedUpdatedAt = &before.UpdatedAt
			}
			c.Force = name == "force_after_policy"
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if name == "fresh" {
				if err != nil || got.Title != *c.Fields.Title || len(b4ServiceHistory(t, s, before.ID)) != 1 {
					t.Fatalf("got=%+v err=%v", got, err)
				}
				return
			}
			if !errors.Is(err, model.ErrConflict) || got != nil {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			b4ServiceSame(t, expected, b4ServiceGet(t, s, before.ID))
			if len(b4ServiceHistory(t, s, before.ID)) != 0 {
				t.Fatal("conflict wrote history")
			}
		})
	}
}

type b5CallbackStore struct{ storage.Store }

func (s *b5CallbackStore) WithTx(_ context.Context, fn func(storage.Store) error) error { return fn(s) }
func TestB5UpdateAndTransition_UnsupportedStore(t *testing.T) {
	for _, name := range []string{"callback_only", "missing_policy_binding", "nil_policy_binding", "missing_transaction"} {
		t.Run(name, func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			switch name {
			case "callback_only":
				svc = NewTaskService(DepsFromFullStore(&b5CallbackStore{Store: s}))
			case "missing_policy_binding", "nil_policy_binding":
				svc.precondEval = func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
					t.Fatal("root policy called")
					return nil
				}
				if name == "nil_policy_binding" {
					svc.updatePolicyFactory = func(storage.Store) PreconditionEvaluator { return nil }
				}
			case "missing_transaction":
				svc.deps.Audit.Progress = nil
			}
			c := b5ServiceCommand(model.TaskStatusNeedsDesign)
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if !errors.Is(err, shared.ErrCapabilityUnavailable) || got != nil {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
			c.Status = nil
			if got, err = svc.UpdateAndTransition(context.Background(), before.ID, c); err != nil || got.Title != *c.Fields.Title {
				t.Fatalf("data-only got=%+v err=%v", got, err)
			}
		})
	}
}
func TestB5UpdateAndTransition_AmbientTransaction(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "rollback"}[fail], func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			if fail {
				b5ServiceAuditTrigger(t, s)
			}
			c := b5ServiceCommand(model.TaskStatusNeedsDesign)
			err := s.WithTx(context.Background(), func(tx storage.Store) error {
				_, err := svc.InTransaction(tx).UpdateAndTransition(context.Background(), before.ID, c)
				return err
			})
			if fail {
				if err == nil {
					t.Fatal("missing audit error")
				}
				b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			after := b4ServiceGet(t, s, before.ID)
			if after.Title != *c.Fields.Title || after.Status != *c.Status || len(b4ServiceHistory(t, s, before.ID)) != 1 {
				t.Fatalf("commit=%+v", after)
			}
		})
	}
}

// Keep time-based stale tokens deterministic without sleeping.
func TestB5UpdateAndTransition_ZeroVersion(t *testing.T) {
	svc, s, before := b4ServiceFixture(t)
	zero := time.Time{}
	c := b5ServiceCommand(model.TaskStatusNeedsDesign)
	c.ExpectedUpdatedAt = &zero
	if _, err := svc.UpdateAndTransition(context.Background(), before.ID, c); !errors.Is(err, model.ErrConflict) {
		t.Fatal(err)
	}
	b4ServiceSame(t, before, b4ServiceGet(t, s, before.ID))
}

func TestB5UpdateAndTransition_ForcedClearAudit(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary_actor", true: "status_only_best_effort"}[fail], func(t *testing.T) {
			svc, s, before := b4ServiceFixture(t)
			before = b5ServiceNeedsDesign(t, s, before)
			c := b5ServiceCommand(model.TaskStatusTodo)
			c.Fields = TaskDataFields{}
			c.Force = true
			c.DesignClear = &TaskDesignClear{Actor: "clear actor", Reason: "clear reason"}
			if fail {
				b5ServiceAuditTrigger(t, s)
			}
			got, err := svc.UpdateAndTransition(context.Background(), before.ID, c)
			if err != nil || got.Status != model.TaskStatusTodo {
				t.Fatalf("got=%+v err=%v", got, err)
			}
			rows := b4ServiceHistory(t, s, before.ID)
			if fail {
				if len(rows) != 0 {
					t.Fatalf("history=%+v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].ChangedBy != c.ChangedBy || rows[0].Reason != c.Reason {
				t.Fatalf("forced clear became authoritative: %+v", rows)
			}
		})
	}
}

func prepareCheckedB5Task(t *testing.T, svc *TaskService, store *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	if _, err := svc.Claim(t.Context(), id, "fixture-owner"); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, id)
	return b4ServiceGet(t, store, id)
}

func TestTaskWSJFCombinedRollbackAndConflict(t *testing.T) {
	svc, store, task := b4ServiceFixture(t)
	task = prepareCheckedB5Task(t, svc, store, task.ID)
	ctx := t.Context()
	one, two := 1, 2
	edit := TaskWSJFEdit{UserValue: &one, TimeCriticality: &one, RiskReduction: &one, JobSize: &two, AgentID: "planner"}
	status := model.TaskStatusCompleted
	cmd := TaskUpdateCommand{
		Fields: TaskDataFields{WSJF: edit}, Status: &status,
		ExpectedUpdatedAt: &task.UpdatedAt, Force: true, ChangedBy: "planner",
	}
	b5ServiceAuditTrigger(t, store)
	if _, err := svc.UpdateAndTransition(ctx, task.ID, cmd); err == nil || !strings.Contains(err.Error(), "B5 audit insert rejected") {
		t.Fatalf("expected audit failure, got %v", err)
	}
	b4ServiceSame(t, task, b4ServiceGet(t, store, task.ID))
	if _, err := store.DB().Exec("DROP TRIGGER b5_fail_history"); err != nil {
		t.Fatal(err)
	}
	scored, err := svc.UpdateAndTransition(ctx, task.ID, cmd)
	if err != nil || scored.WSJF != "1.50" || scored.Status != status || scored.ScoredBy != "planner" {
		t.Fatalf("combined score: %+v, err=%v", scored, err)
	}
	clear := TaskDataUpdate{Fields: TaskDataFields{WSJF: TaskWSJFEdit{Clear: true}}, ExpectedUpdatedAt: &task.UpdatedAt}
	if _, err := svc.UpdateData(ctx, task.ID, clear); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("stale clear: %v", err)
	}
	b4ServiceSame(t, scored, b4ServiceGet(t, store, task.ID))
	clear.ExpectedUpdatedAt = &scored.UpdatedAt
	cleared, err := svc.UpdateData(ctx, task.ID, clear)
	if err != nil || cleared.TaskWSJF != nil || cleared.WSJF != "" {
		t.Fatalf("clear: %+v, err=%v", cleared, err)
	}
}
