package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func b4ServiceFixture(t *testing.T) (*TaskService, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	svc, s := newPluginTestTaskService(t)
	task, err := svc.Create(context.Background(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, s), Title: "B4 original", Description: "original description", AssignedTo: "durable-owner", EstimatedHours: 3}, WithoutDefaultBacklogResolution())
	if err != nil {
		t.Fatal(err)
	}
	return svc, s, task
}
func b4ServiceGet(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	row, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func b4ServiceSame(t *testing.T, a, b *model.Task) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("row changed: before=%+v after=%+v", a, b)
	}
}
func b4ServiceHistory(t *testing.T, s *sqlite.SQLiteStore, id string) []model.StatusTransition {
	t.Helper()
	rows, err := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
func b4ServiceOwned(t *testing.T, svc *TaskService, task *model.Task, owner string) *model.Task {
	t.Helper()
	row, err := svc.Claim(context.Background(), task.ID, owner)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

type b4ServiceReadRace struct {
	*sqlite.SQLiteStore
	nth, reads int
	winner     *model.Task
}

func (s *b4ServiceReadRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	s.reads++
	if s.nth > 0 && s.nth == s.reads {
		marker := "B4 intervening winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}

func TestB4Characterization_ServiceOptionSemantics(t *testing.T) {
	ctx := context.Background()
	historical := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	paths := b4ServiceOperationRows(ctx, historical)
	for _, path := range paths {
		for _, skip := range []bool{false, true} {
			t.Run(path.name+map[bool]string{true: "/skip_audit", false: "/audit"}[skip], func(t *testing.T) {
				b4RunServiceOperation(t, path, skip, historical)
			})
		}
	}
	t.Run("Update_ignores_lifecycle_options", func(t *testing.T) {
		b4ServiceCharacterizationUpdateIgnoresLifecycleOptions(t, ctx, historical)
	})
	t.Run("option_order_and_error_precedence", func(t *testing.T) {
		b4ServiceCharacterizationOptionOrderAndErrorPrecedence(t, ctx, historical)
	})
	t.Run("no_option_snapshot_CAS", func(t *testing.T) {
		b4ServiceCharacterizationNoOptionSnapshotCas(t, ctx, historical)
	})
	t.Run("raw_timestamp_tristate_and_narrow_policy", func(t *testing.T) {
		b4ServiceCharacterizationRawTimestampTristateAndNarrowPolicy(t, ctx, historical)
	})
	t.Run("same_status_and_owned_target", func(t *testing.T) {
		b4ServiceCharacterizationSameStatusAndOwnedTarget(t, ctx, historical)
	})
}

type b4ServiceOperation struct {
	name   string
	atomic bool
	status model.TaskStatus
	run    func(*TaskService, string, bool, *storage.PendingEscalation) (*model.Task, error)
}

func b4ServiceOperationRows(ctx context.Context, historical time.Time) []b4ServiceOperation {
	return []b4ServiceOperation{
		{"Transition", false, model.TaskStatusCompleted, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.TransitionTask(ctx, id, TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, ClaimedBy: "ignored", CompletedAt: &historical, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"TransitionAndClearClaim", false, model.TaskStatusCompleted, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.TransitionTaskAndClearClaim(ctx, id, TaskClearClaimCommand{Status: model.TaskStatusCompleted, Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"ApplyLifecycleUpdate", false, model.TaskStatusBlocked, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			status := model.TaskStatusBlocked
			return s.ApplyTaskLifecycle(ctx, id, TaskLifecycleCommand{Status: &status, Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip})
		}},
		{"Block", false, model.TaskStatusBlocked, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.BlockTask(ctx, id, TaskClaimClearIntent{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"Fail", false, model.TaskStatusBlocked, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.FailTask(ctx, id, TaskClaimClearIntent{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"Escalate", false, model.TaskStatusEscalated, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.EscalateTask(ctx, id, TaskClaimClearIntent{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"Pause_interactive", false, model.TaskStatusEscalated, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.PauseTask(ctx, id, TaskPauseCommand{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"Pause_atomic", true, model.TaskStatusEscalated, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.PauseTask(ctx, id, TaskPauseCommand{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}})
		}},
		{"PauseWithEscalation", true, model.TaskStatusEscalated, func(s *TaskService, id string, skip bool, pending *storage.PendingEscalation) (*model.Task, error) {
			return s.PauseTaskWithEscalation(ctx, id, TaskPauseEscalationCommand{Reason: "reason", Force: true, ChangedBy: "auditor", SkipAudit: skip, DesignClear: &TaskDesignClear{Actor: "operator", Reason: "unused"}, Pending: pending})
		}},
	}
}

func b4RunServiceOperation(t *testing.T, path b4ServiceOperation, skip bool, historical time.Time) {
	t.Helper()
	ctx := context.Background()

	svc, s, task := b4ServiceFixture(t)
	owned := b4ServiceOwned(t, svc, task, "owner")
	if path.status == model.TaskStatusCompleted {
		enterCheckedWorkForTest(t, svc, task.ID)
	}
	beforeHistory := len(b4ServiceHistory(t, s, task.ID))
	checks := 0
	options := []TaskServiceOption{WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
		checks++
		return model.ErrForbidden
	})}
	if path.atomic {
		options = append(options, WithEscalationPauseStore(s))
	}
	svc = NewTaskService(DepsFromFullStore(s), options...)
	pending := &storage.PendingEscalation{PauseID: "B4-pause", TaskID: task.ID, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: json.RawMessage(`{"event":"characterization"}`), CreatedAt: time.Now()}
	after, err := path.run(svc, task.ID, skip, pending)
	if err != nil {
		t.Fatal(err)
	}
	if checks != 0 || after.Status != path.status || after.AssignedTo != owned.AssignedTo {
		t.Fatalf("checks=%d row=%+v", checks, after)
	}
	if path.name == "ApplyLifecycleUpdate" {
		if after.ClaimedBy != "owner" || after.ClaimedAt == nil {
			t.Fatalf("raw apply unexpectedly cleared claim: %+v", after)
		}
	} else if after.ClaimedBy != "" || after.ClaimedAt != nil {
		t.Fatalf("claim not cleared: %+v", after)
	}
	if path.status == model.TaskStatusCompleted {
		if after.CompletedAt == nil {
			t.Fatal("completion clock missing")
		}
		if path.name == "Transition" && !after.CompletedAt.Equal(historical) {
			t.Fatalf("override=%v", after.CompletedAt)
		}
		if path.name == "TransitionAndClearClaim" && after.CompletedAt.Equal(historical) {
			t.Fatal("clear-claim consumed ignored override")
		}
	}
	history := b4ServiceHistory(t, s, task.ID)
	want := beforeHistory
	if !skip || path.status == model.TaskStatusCompleted {
		want++
	}
	if len(history) != want {
		t.Fatalf("history=%+v want count=%d", history, want)
	}
	if !skip || path.status == model.TaskStatusCompleted {
		last := history[len(history)-1]
		if last.ChangedBy != "auditor" || last.Reason != "reason" {
			t.Fatalf("audit=%+v", last)
		}
	}
	if path.name == "PauseWithEscalation" {
		rows, err := s.ListPendingEscalations(ctx, "", 10)
		if err != nil || len(rows) != 1 || rows[0].PauseID != pending.PauseID {
			t.Fatalf("pending=%+v err=%v", rows, err)
		}
	}

}

func TestB4Characterization_DesignTaskTransitions(t *testing.T) {
	ctx := context.Background()
	t.Run("create_review_claim_continuity", func(t *testing.T) {
		svc, s, task := b4ServiceFixture(t)
		task = b4ServiceOwned(t, svc, task, "author")
		designs := NewDesignService(s, WithTaskLifecyclePort(svc))
		design, err := designs.Create(ctx, model.CreateDesign{TaskID: task.ID, Content: "B4 design", Author: "author"})
		if err != nil {
			t.Fatal(err)
		}
		ready := b4ServiceGet(t, s, task.ID)
		if ready.Status != model.TaskStatusDesignReady || ready.ClaimedBy != "author" || ready.AssignedTo != "author" || !reflect.DeepEqual(ready.ClaimedAt, task.ClaimedAt) {
			t.Fatalf("store continuity=%+v", ready)
		}
		if err := recordCharacterizationStructuralReview(ctx, s, design); err != nil {
			t.Fatal(err)
		}
		approved := b4ServiceGet(t, s, task.ID)
		if approved.Status != model.TaskStatusDesignReady || approved.ClaimedBy != "author" || approved.AssignedTo != "author" || !reflect.DeepEqual(approved.ClaimedAt, task.ClaimedAt) {
			t.Fatalf("review continuity=%+v", approved)
		}
		for _, row := range b4ServiceHistory(t, s, task.ID) {
			if row.ToStatus == "needs_design" || row.ToStatus == "design_ready" || row.ToStatus == "ready_for_implementation" {
				if row.ChangedBy != model.SystemAgentID {
					t.Fatalf("design actor=%+v", row)
				}
			}
		}
	})
	t.Run("attested_claim_continuity", func(t *testing.T) {
		svc, store, task := b4ServiceFixture(t)
		task = b4ServiceOwned(t, svc, task, "author")
		content := `<problem_analysis>context</problem_analysis><proposed_solution>existing solution<alternatives_considered>other</alternatives_considered></proposed_solution><implementation_plan>implement<phases>test</phases></implementation_plan><technical_decisions>reuse</technical_decisions><testing_strategy>verify</testing_strategy><risk_assessment>compatibility</risk_assessment>`
		design, err := NewDesignService(store, WithTaskLifecyclePort(svc)).Create(ctx, model.CreateDesign{TaskID: task.ID, Content: content, Author: "author"})
		if err != nil {
			t.Fatal(err)
		}
		structural, err := designgate.NewDesignReviewPipeline("local", NewKnowledgeService(store).SearchDesignDecisions).Run(ctx, designgate.DesignInput{Document: designgate.ParseSections(content), TaskID: task.ID, ProjectID: task.ProjectID})
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := NewReviewResultService(store).RecordStructuralDesignReview(ctx, design, structural)
		if err != nil {
			t.Fatal(err)
		}
		out, err := NewDesignAttestationService(store, svc).Attest(ctx, DesignAttestationCommand{TaskID: task.ID, StructuralReviewID: receipt.ID, ReviewerID: "reviewer", ReviewerKind: "agent", Verdict: "APPROVED"})
		if err != nil {
			t.Fatal(err)
		}
		if out.Task.Status != model.TaskStatusReadyForImplementation || out.Task.ClaimedBy != "author" || out.Task.AssignedTo != "author" || !reflect.DeepEqual(out.Task.ClaimedAt, task.ClaimedAt) {
			t.Fatalf("attestation continuity: %+v", out.Task)
		}
	})
	t.Run("create_rolls_back_design_when_transition_refused", func(t *testing.T) {
		base, store, task := b4ServiceFixture(t)
		if _, err := base.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "setup", Force: true}); err != nil {
			t.Fatal(err)
		}
		before := b4ServiceGet(t, store, task.ID)
		guarded := NewTaskService(DepsFromFullStore(store), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return model.ErrConflict }))
		designs := NewDesignService(store, WithTaskLifecyclePort(guarded))
		design, err := designs.Create(ctx, model.CreateDesign{TaskID: task.ID, Content: "B4 failing transition", Author: "author"})
		if !errors.Is(err, model.ErrConflict) || design != nil {
			t.Fatalf("Create swallowed refused transition: design=%+v err=%v", design, err)
		}
		if stored, err := store.GetDesignByTaskID(ctx, task.ID); !errors.Is(err, model.ErrNotFound) || stored != nil {
			t.Fatalf("refused transition left a design committed: stored=%+v err=%v", stored, err)
		}
		b4ServiceSame(t, before, b4ServiceGet(t, store, task.ID))
	})
	for _, sentinel := range []error{model.ErrInvalid, model.ErrConflict, errors.New("B4 infrastructure")} {
		t.Run(sentinel.Error(), func(t *testing.T) {
			svc, s, task := b4ServiceFixture(t)
			_, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusNeedsDesign, Reason: "setup", Force: true})
			if err != nil {
				t.Fatal(err)
			}
			svc = NewTaskService(DepsFromFullStore(s), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error { return sentinel }))
			designs := NewDesignService(s, WithTaskLifecyclePort(svc))
			before := b4ServiceGet(t, s, task.ID)
			err = designs.TransitionTaskPath(ctx, task.ID, "design transition", "design_ready")
			if errors.Is(sentinel, model.ErrInvalid) {
				if err != nil {
					t.Fatalf("invalid should be swallowed: %v", err)
				}
			} else if !errors.Is(err, sentinel) {
				t.Fatalf("infrastructure/conflict swallowed: %v", err)
			}
			b4ServiceSame(t, before, b4ServiceGet(t, s, task.ID))
		})
	}
}

func TestB4Characterization_WorkflowEntrySelector(t *testing.T) {
	ctx := context.Background()
	for _, race := range []bool{false, true} {
		t.Run(map[bool]string{false: "changed_and_same_status", true: "stale_before_selector"}[race], func(t *testing.T) {
			base, s, task := b4ServiceFixture(t)
			task = b4ServiceOwned(t, base, task, "owner")
			def := &process.ProcessDefinition{Name: "B4 workflow", Initial: "working", States: map[string]process.State{"working": {Name: "working", ExecutorAction: "execute"}, "checked": {Name: "checked", Terminal: true, TerminalKind: process.TerminalKindSuccess}}, Transitions: map[string][]string{"working": {"checked"}}, Preconditions: []process.PreconditionBinding{{From: "working", To: "checked", Check: "B4-check"}}}
			wrap := &b4ServiceReadRace{SQLiteStore: s}
			storageChecks, executionChecks := 0, 0
			svc := NewTaskService(DepsFromFullStore(wrap), WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
				storageChecks++
				return nil
			}), WithExecutionPreconditionEvaluator(func(context.Context, *model.Task, *process.ProcessDefinition, string, string) error {
				executionChecks++
				return nil
			}))
			if race {
				wrap.nth = 1
				err := svc.EnterWorkflowState(ctx, task.ID, "owner", "", "working")
				if !errors.Is(err, model.ErrConflict) || storageChecks != 0 || executionChecks != 0 {
					t.Fatalf("stale selector: %v checks=%d/%d", err, storageChecks, executionChecks)
				}
				b4ServiceSame(t, wrap.winner, b4ServiceGet(t, s, task.ID))
				progress, e := s.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
				if e != nil || len(progress) != 0 {
					t.Fatalf("refused receipt=%+v %v", progress, e)
				}
				return
			}
			if err := svc.EnterWorkflowState(ctx, task.ID, "owner", "", "working"); err != nil {
				t.Fatal(err)
			}
			before := b4ServiceGet(t, s, task.ID)
			history := len(b4ServiceHistory(t, s, task.ID))
			if err := svc.EnterWorkflowState(ctx, task.ID, "owner", "working", "checked"); err != nil {
				t.Fatal(err)
			}
			after := b4ServiceGet(t, s, task.ID)
			if storageChecks != 1 || executionChecks != 1 || after.Status != before.Status || after.UpdatedAt.Equal(before.UpdatedAt) || len(b4ServiceHistory(t, s, task.ID)) != history {
				t.Fatalf("selector counts=%d/%d before=%+v after=%+v", storageChecks, executionChecks, before, after)
			}
			progress, err := s.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
			if err != nil || len(progress) != 2 || !strings.Contains(progress[1].Notes, `"state":"checked"`) {
				t.Fatalf("observations=%+v err=%v", progress, err)
			}
		})
	}
}

func TestB4Characterization_OtherLifecyclePolicies(t *testing.T) {
	ctx := context.Background()
	t.Run("release_owner_coordinator_and_empty_recovery", func(t *testing.T) {
		b4LifecycleCharacterizationReleaseOwnerCoordinatorAndEmptyRecovery(t, ctx)
	})
	t.Run("repair_zombie", func(t *testing.T) {
		b4LifecycleCharacterizationRepairZombie(t, ctx)
	})
	t.Run("remote_synthesis_and_completion", func(t *testing.T) {
		b4LifecycleCharacterizationRemoteSynthesisAndCompletion(t, ctx)
	})
	t.Run("adoption_and_lock_handoff", func(t *testing.T) {
		b4LifecycleCharacterizationAdoptionAndLockHandoff(t, ctx)
	})
	t.Run("completion_lock_claim_in_transaction", func(t *testing.T) {
		b4LifecycleCharacterizationCompletionLockClaimInTransaction(t, ctx)
	})
	t.Run("timeout_conflict_is_skipped", func(t *testing.T) {
		b4LifecycleCharacterizationTimeoutConflictIsSkipped(t, ctx)
	})
	t.Run("timeout_reclaim", func(t *testing.T) {
		b4LifecycleCharacterizationTimeoutReclaim(t, ctx)
	})
}

type b4ReclaimRace struct {
	*sqlite.SQLiteStore
	winner *model.Task
}

func (s *b4ReclaimRace) ListReclaimableClaimedTasks(ctx context.Context, cutoff time.Time) ([]model.Task, error) {
	rows, err := s.SQLiteStore.ListReclaimableClaimedTasks(ctx, cutoff)
	if err != nil {
		return nil, err
	}
	if len(rows) > 0 && s.winner == nil {
		marker := "B4 reclaim winner"
		s.winner, err = s.UpdateTask(ctx, rows[0].ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &rows[0].UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func b4ServiceCharacterizationUpdateIgnoresLifecycleOptions(t *testing.T, ctx context.Context, historical time.Time) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	title := "updated"
	after, err := svc.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{Title: &title}})
	if err != nil {
		t.Fatal(err)
	}
	expected := *task
	expected.Title = title
	expected.UpdatedAt = after.UpdatedAt
	b4ServiceSame(t, &expected, after)
	if len(b4ServiceHistory(t, s, task.ID)) != 0 {
		t.Fatal("data update wrote history")
	}

}

func b4ServiceCharacterizationOptionOrderAndErrorPrecedence(t *testing.T, ctx context.Context, historical time.Time) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	title := "winner"
	_, err := svc.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{Title: &title}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: "invalid", Reason: "reason", ExpectedUpdatedAt: &task.UpdatedAt}); !errors.Is(err, model.ErrConflict) {
		t.Fatalf("snapshot precedes target validation: %v", err)
	}
	empty := ""
	if _, err = svc.UpdateData(ctx, "missing", TaskDataUpdate{Fields: TaskDataFields{Priority: &empty}}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("priority precedes read: %v", err)
	}
	_ = s

}

func b4ServiceCharacterizationNoOptionSnapshotCas(t *testing.T, ctx context.Context, historical time.Time) {
	t.Helper()

	_, s, task := b4ServiceFixture(t)
	wrap := &b4ServiceReadRace{SQLiteStore: s, nth: 1}
	svc := NewTaskService(DepsFromFullStore(wrap))
	title := "loser"
	_, err := svc.UpdateData(ctx, task.ID, TaskDataUpdate{Fields: TaskDataFields{Title: &title}})
	if !errors.Is(err, model.ErrConflict) || wrap.winner == nil {
		t.Fatalf("CAS=%v", err)
	}
	b4ServiceSame(t, wrap.winner, b4ServiceGet(t, s, task.ID))

}

func b4ServiceCharacterizationRawTimestampTristateAndNarrowPolicy(t *testing.T, ctx context.Context, historical time.Time) {
	t.Helper()

	for _, shape := range []string{"omitted", "null", "value"} {
		t.Run(shape, func(t *testing.T) {
			svc, s, task := b4ServiceFixture(t)
			initial := &historical
			task = updateTaskLifecycleForServiceTest(t, ctx, s, task.ID, testTaskLifecycleUpdate{claimedAt: &initial, completedAt: &initial})
			patch := testTaskLifecycleUpdate{}
			var value *time.Time
			if shape == "null" {
				patch.claimedAt = &value
				patch.completedAt = &value
			}
			if shape == "value" {
				v := historical.Add(time.Hour)
				value = &v
				patch.claimedAt = &value
				patch.completedAt = &value
			}
			after, err := svc.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{Status: patch.Status(), ClaimedBy: patch.ClaimedBy(), ClaimedAt: patch.ClaimedAt(), CompletedAt: patch.CompletedAt(), AssignedTo: patch.AssignedTo(), ExpectedUpdatedAt: patch.ExpectedUpdatedAt(), Reason: "raw"})
			if err != nil {
				t.Fatal(err)
			}
			want := initial
			if shape != "omitted" {
				want = value
			}
			if !reflect.DeepEqual(after.ClaimedAt, want) || !reflect.DeepEqual(after.CompletedAt, want) || after.ClaimedBy != "" {
				t.Fatalf("timestamps=%+v want=%v", after, want)
			}
		})
	}
	_, s, task := b4ServiceFixture(t)
	needs := model.TaskStatusNeedsDesign
	task = updateTaskLifecycleForServiceTest(t, ctx, s, task.ID, testTaskLifecycleUpdate{status: &needs})
	checks := 0
	svc := NewTaskService(DepsFromFullStore(s), WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
		checks++
		return model.ErrForbidden
	}))
	todo := model.TaskStatusTodo
	// A non-forced status change evaluates the edge's bound preconditions.
	after, err := svc.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{Status: &todo, Reason: "raw clear"})
	if !errors.Is(err, model.ErrForbidden) || checks != 1 || after != nil {
		t.Fatalf("raw lifecycle precondition: %v checks=%d row=%+v", err, checks, after)
	}
	// Force keeps the narrower policy: no precondition evaluation.
	after, err = svc.ApplyTaskLifecycle(ctx, task.ID, TaskLifecycleCommand{Status: &todo, Reason: "raw clear", Force: true})
	if err != nil || checks != 1 || after.Status != todo {
		t.Fatalf("raw forced lifecycle: %v checks=%d row=%+v", err, checks, after)
	}

}

func b4ServiceCharacterizationSameStatusAndOwnedTarget(t *testing.T, ctx context.Context, historical time.Time) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	if _, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "unowned", Force: true}); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("missing claimant=%v", err)
	}
	after, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "owned", Force: true, ClaimedBy: " owner "})
	if err != nil {
		t.Fatal(err)
	}
	if after.ClaimedBy != "owner" || after.AssignedTo != "owner" || after.ClaimedAt == nil {
		t.Fatalf("owned=%+v", after)
	}
	history := len(b4ServiceHistory(t, s, task.ID))
	again, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "same", ClaimedBy: "next"})
	if err != nil {
		t.Fatal(err)
	}
	if again.ClaimedBy != "next" || again.AssignedTo != "next" || again.UpdatedAt.Equal(after.UpdatedAt) || len(b4ServiceHistory(t, s, task.ID)) != history+1 {
		t.Fatalf("same-status effects=%+v", again)
	}

}

func b4LifecycleCharacterizationReleaseOwnerCoordinatorAndEmptyRecovery(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	task = b4ServiceOwned(t, svc, task, "owner")
	if _, err := svc.Release(ctx, task.ID, "foreign", "release"); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("foreign=%v", err)
	}
	b4ServiceSame(t, task, b4ServiceGet(t, s, task.ID))
	after, err := svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "coordinator release")
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.TaskStatusTodo || after.ClaimedBy != "" || after.ClaimedAt != nil || after.AssignedTo != "owner" {
		t.Fatalf("release=%+v", after)
	}
	if _, err := s.DB().Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE tasks SET status='claimed',claimed_by='',claimed_at=NULL WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "recover empty"); err != nil {
		t.Fatal(err)
	}
	if b4ServiceGet(t, s, task.ID).Status != model.TaskStatusTodo {
		t.Fatal("empty recovery failed")
	}

}

func b4LifecycleCharacterizationRepairZombie(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	if _, err := svc.RepairZombie(ctx, task.ID, "foreign", "repair"); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("repair owner=%v", err)
	}
	row, err := svc.RepairZombie(ctx, task.ID, taskpolicy.CoordinatorAgentID, "repair")
	if err != nil {
		t.Fatal(err)
	}
	b4ServiceSame(t, task, row)
	if _, err := s.DB().Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE tasks SET status='claimed',claimed_by='',claimed_at=NULL WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	repaired, err := svc.RepairZombie(ctx, task.ID, taskpolicy.CoordinatorAgentID, "repair")
	if err != nil {
		t.Fatal(err)
	}
	if repaired.Status != model.TaskStatusTodo || repaired.ClaimedBy != "" || repaired.ClaimedAt != nil || repaired.AssignedTo != task.AssignedTo {
		t.Fatalf("repaired=%+v", repaired)
	}

}

func b4LifecycleCharacterizationRemoteSynthesisAndCompletion(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	stamp := time.Date(2025, 2, 3, 4, 5, 6, 7, time.UTC)
	target := RemoteLifecycleTarget{Status: model.TaskStatusInProgress, UpdatedAt: stamp}
	meta := RemoteLifecycleMetadata{Source: "cloud", WorkerID: "worker", Reason: " sync "}
	if _, err := svc.ReconcileRemoteLifecycle(ctx, task.ID, target, "foreign", meta); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("remote owner=%v", err)
	}
	after, err := svc.ReconcileRemoteLifecycle(ctx, task.ID, target, taskpolicy.CoordinatorAgentID, meta)
	if err != nil {
		t.Fatal(err)
	}
	if after.ClaimedBy != "c2:worker" || after.AssignedTo != "c2:worker" || after.ClaimedAt == nil || !after.ClaimedAt.Equal(stamp) {
		t.Fatalf("synthesized=%+v", after)
	}
	if _, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusReviewing}); err != nil {
		t.Fatal(err)
	}
	enterCheckedWorkForTest(t, svc, task.ID)
	target.Status = model.TaskStatusCompleted
	done, err := svc.ReconcileRemoteLifecycle(ctx, task.ID, target, taskpolicy.CoordinatorAgentID, meta)
	if err != nil {
		t.Fatal(err)
	}
	if done.CompletedAt == nil || !done.CompletedAt.Equal(stamp) || done.ClaimedBy != "" || done.ClaimedAt != nil || done.AssignedTo != "c2:worker" {
		t.Fatalf("remote completion=%+v", done)
	}
	rows := b4ServiceHistory(t, s, task.ID)
	if len(rows) != 4 || !strings.Contains(rows[0].Reason, "synthesized") || rows[0].ChangedBy != taskpolicy.CoordinatorAgentID {
		t.Fatalf("remote audit=%+v", rows)
	}

}

func b4LifecycleCharacterizationAdoptionAndLockHandoff(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	adopted, err := svc.AdoptRedispatchClaim(ctx, task.ID, "worker", "adopt")
	if err != nil || adopted {
		t.Fatalf("unclaimed adoption=%v %v", adopted, err)
	}
	if _, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "reserve", Force: true, ClaimedBy: daemonproto.RedispatchClaimant}); err != nil {
		t.Fatal(err)
	}
	adopted, err = svc.AdoptRedispatchClaim(ctx, task.ID, " worker ", "adopt")
	if err != nil || !adopted {
		t.Fatalf("adopt=%v %v", adopted, err)
	}
	after := b4ServiceGet(t, s, task.ID)
	if after.ClaimedBy != "worker" || after.AssignedTo != "worker" || after.ClaimedAt == nil {
		t.Fatalf("adoption=%+v", after)
	}
	adopted, err = svc.AdoptRedispatchClaim(ctx, task.ID, "next", "adopt")
	if err != nil || adopted {
		t.Fatalf("idempotent=%v %v", adopted, err)
	}
	b4ServiceSame(t, after, b4ServiceGet(t, s, task.ID))
	if err := svc.ReclaimCompletionLockClaim(ctx, task.ID, "worker", "locker"); err == nil {
		t.Fatal("handoff without ambient transaction")
	}
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		return svc.InTransaction(tx).ReclaimCompletionLockClaim(ctx, task.ID, "worker", "locker")
	}); err != nil {
		t.Fatal(err)
	}
	handed := b4ServiceGet(t, s, task.ID)
	if handed.Status != after.Status || handed.ClaimedBy != "locker" || handed.AssignedTo != "locker" {
		t.Fatalf("handoff=%+v", handed)
	}
	if _, err := svc.ClaimForCompletionLock(ctx, task.ID, "locker"); err == nil {
		t.Fatal("lock claim without transaction")
	}

}

func b4LifecycleCharacterizationCompletionLockClaimInTransaction(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, store, task := b4ServiceFixture(t)
	if _, err := svc.ClaimForCompletionLock(ctx, task.ID, "locker"); err == nil {
		t.Fatal("lock claim needs transaction")
	}
	if err := store.WithTx(ctx, func(tx storage.Store) error {
		_, err := svc.InTransaction(tx).ClaimForCompletionLock(ctx, task.ID, "locker")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after := b4ServiceGet(t, store, task.ID)
	if after.Status != model.TaskStatusClaimed || after.ClaimedBy != "locker" || after.AssignedTo != "locker" || after.ClaimedAt == nil {
		t.Fatalf("lock claim=%+v", after)
	}
	if rows := b4ServiceHistory(t, store, task.ID); len(rows) != 1 || rows[0].ChangedBy != "locker" {
		t.Fatalf("lock audit=%+v", rows)
	}

}

func b4LifecycleCharacterizationTimeoutConflictIsSkipped(t *testing.T, ctx context.Context) {
	t.Helper()

	base, store, task := b4ServiceFixture(t)
	b4ServiceOwned(t, base, task, "owner")
	old := time.Now().Add(-2 * time.Hour)
	if _, err := store.DB().Exec(`UPDATE tasks SET claimed_at=? WHERE id=?`, timefmt.Format(old), task.ID); err != nil {
		t.Fatal(err)
	}
	beforeHistory := b4ServiceHistory(t, store, task.ID)
	wrapped := &b4ReclaimRace{SQLiteStore: store}
	svc := NewTaskService(DepsFromFullStore(wrapped))
	n, err := svc.ReclaimTimedOutTasks(ctx, time.Hour)
	if err != nil || n != 0 || wrapped.winner == nil {
		t.Fatalf("skip=%d err=%v winner=%+v", n, err, wrapped.winner)
	}
	b4ServiceSame(t, wrapped.winner, b4ServiceGet(t, store, task.ID))
	if !reflect.DeepEqual(beforeHistory, b4ServiceHistory(t, store, task.ID)) {
		t.Fatal("conflicted reclaim wrote history")
	}

}

func b4LifecycleCharacterizationTimeoutReclaim(t *testing.T, ctx context.Context) {
	t.Helper()

	svc, s, task := b4ServiceFixture(t)
	task = b4ServiceOwned(t, svc, task, "owner")
	old := time.Now().Add(-2 * time.Hour)
	if _, err := s.DB().Exec(`UPDATE tasks SET claimed_at=? WHERE id=?`, timefmt.Format(old), task.ID); err != nil {
		t.Fatal(err)
	}
	n, err := svc.ReclaimTimedOutTasks(ctx, time.Hour)
	if err != nil || n != 1 {
		t.Fatalf("reclaim=%d err=%v", n, err)
	}
	after := b4ServiceGet(t, s, task.ID)
	if after.Status != model.TaskStatusTodo || after.ClaimedBy != "" || after.ClaimedAt != nil || after.AssignedTo != "owner" {
		t.Fatalf("timeout=%+v", after)
	}
	rows := b4ServiceHistory(t, s, task.ID)
	if rows[len(rows)-1].ChangedBy != model.SystemAgentID {
		t.Fatalf("timeout actor=%+v", rows)
	}

}

func recordCharacterizationStructuralReview(ctx context.Context, s storage.ReviewResultStore, d *model.Design) error {
	_, err := NewReviewResultService(s).RecordStructuralDesignReview(ctx, d, &pluginreview.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: pluginreview.DispositionNeedsRevision, ChecksRun: []string{"fixture-check"}, CheckResults: []pluginreview.StructuralCheck{{Name: "fixture-check", Completed: true}}, Findings: []pluginreview.Finding{}})
	return err
}
