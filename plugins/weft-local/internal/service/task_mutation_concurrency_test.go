package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// The read hook returns the old snapshot after a real successful competing write.
// The policy hook moves that write past validation for the transition discriminator.
type b4MutationRace struct {
	*sqlite.SQLiteStore
	armed         bool
	winner        *model.Task
	winnerEffects []string
	writes        int
	auditWrites   int
}

func (s *b4MutationRace) intervene(ctx context.Context, row *model.Task) error {
	marker := "B4 concurrency winner"
	var err error
	if row.Status == model.TaskStatusClaimed && row.ClaimedBy == "" {
		row, err = s.SQLiteStore.UpdateTaskLifecycle(ctx, row.ID, clearClaimPatch(model.TaskStatusTodo, row.Status, row.UpdatedAt))
		if err != nil {
			return err
		}
	}
	s.winner, err = s.SQLiteStore.UpdateTask(ctx, row.ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
	return err
}

func (s *b4MutationRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err == nil && s.armed {
		s.armed = false
		err = s.intervene(ctx, row)
	}
	return row, err
}

type b4MutationRow struct {
	name    string
	atomic  bool
	pending bool
	data    bool
	raw     bool
	status  model.TaskStatus
	run     func(*TaskService, string, *time.Time, *storage.PendingEscalation, bool) (*model.Task, error)
}

func b4TypedMutationRows() []b4MutationRow {
	return []b4MutationRow{
		{"UpdateData", false, false, true, false, model.TaskStatusInProgress, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			title := "B4 requested title"
			return svc.UpdateData(ctx, id, TaskDataUpdate{Fields: TaskDataFields{Title: &title}, ExpectedUpdatedAt: at})
		}},
		{"TransitionTask", false, false, false, false, model.TaskStatusCompleted, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.TransitionTask(ctx, id, TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"TransitionTaskAndClearClaim", false, false, false, false, model.TaskStatusBlocked, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.TransitionTaskAndClearClaim(ctx, id, TaskClearClaimCommand{Status: model.TaskStatusBlocked, Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"ApplyTaskLifecycle", false, false, false, true, model.TaskStatusBlocked, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			status := model.TaskStatusBlocked
			return svc.ApplyTaskLifecycle(ctx, id, TaskLifecycleCommand{Status: &status, Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"BlockTask", false, false, false, false, model.TaskStatusBlocked, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.BlockTask(ctx, id, TaskClaimClearIntent{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"FailTask", false, false, false, false, model.TaskStatusBlocked, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.FailTask(ctx, id, TaskClaimClearIntent{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"EscalateTask", false, false, false, false, model.TaskStatusEscalated, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.EscalateTask(ctx, id, TaskClaimClearIntent{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"PauseTask/interactive", false, false, false, false, model.TaskStatusEscalated, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.PauseTask(ctx, id, TaskPauseCommand{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"PauseTask/atomic", true, false, false, false, model.TaskStatusEscalated, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.PauseTask(ctx, id, TaskPauseCommand{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force})
		}},
		{"PauseTaskWithEscalation", true, true, false, false, model.TaskStatusEscalated, func(svc *TaskService, id string, at *time.Time, pending *storage.PendingEscalation, force bool) (*model.Task, error) {
			ctx := context.Background()
			return svc.PauseTaskWithEscalation(ctx, id, TaskPauseEscalationCommand{Reason: "B4 mutation", ExpectedUpdatedAt: at, Force: force, Pending: pending})
		}},
	}
}

func TestB4TaskMutationConflict(t *testing.T) {
	rows := b4TypedMutationRows()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			for _, arm := range []string{"stale_at_entry", "intervening_after_snapshot", "fresh_positive_control"} {
				t.Run(arm, func(t *testing.T) { b4RunMutationArm(t, row, arm, false, true) })
			}
			t.Run("force_intervening", func(t *testing.T) { b4RunMutationArm(t, row, "intervening_after_snapshot", true, true) })
			if row.atomic {
				t.Run("without_queue", func(t *testing.T) { b4RunMutationArm(t, row, "fresh_positive_control", false, false) })
			}
		})
	}
}

func b4RunMutationArm(t *testing.T, row b4MutationRow, arm string, force, queue bool) {
	t.Helper()
	ctx := context.Background()
	base, store, task := b4ServiceFixture(t)
	task = b4ServiceWorking(t, base, task)
	if row.status == model.TaskStatusCompleted {
		var err error
		task, err = base.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusReviewing, Force: true, SkipAudit: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	if queue {
		b4MutationQueue(t, store, task.ID)
	}
	before := b4MutationEffects(t, store, task.ID)
	race := &b4MutationRace{SQLiteStore: store}
	options := []TaskServiceOption{}
	if row.atomic {
		options = append(options, WithEscalationPauseStore(race))
	}
	checks := 0
	options = append(options, WithPreconditionEvaluator(func(ctx context.Context, current *model.Task, _, _ model.TaskStatus) error {
		checks++
		if arm == "intervening_after_snapshot" && !force && !row.data && !row.raw {
			return race.intervene(ctx, current)
		}
		return nil
	}))
	svc := NewTaskService(DepsFromFullStore(race), options...)
	var at *time.Time
	if arm != "intervening_after_snapshot" {
		at = &task.UpdatedAt
	}
	if arm == "stale_at_entry" {
		if err := race.intervene(ctx, task); err != nil {
			t.Fatal(err)
		}
	} else if arm == "intervening_after_snapshot" && (force || row.data || row.raw) {
		race.armed = true
	}
	pending := &storage.PendingEscalation{PauseID: "B4 conflict pause", TaskID: task.ID, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: json.RawMessage(`{"event":"B4 conflict"}`), CreatedAt: time.Now()}
	after, err := row.run(svc, task.ID, at, pending, force)
	if arm != "fresh_positive_control" {
		b4AssertMutationConflict(t, store, task, race, before, after, err)
		wantWrites := 1
		if arm == "stale_at_entry" {
			wantWrites = 0
		}
		if race.writes != wantWrites {
			t.Fatalf("persistence attempts=%d want=%d", race.writes, wantWrites)
		}
		if arm == "stale_at_entry" && checks != 0 {
			t.Fatalf("policy ran on stale snapshot: %d", checks)
		}
		if arm == "intervening_after_snapshot" && !force && !row.data && !row.raw && checks != 1 {
			t.Fatalf("policy seam was not exercised: %d", checks)
		}
		return
	}
	if race.writes != 1 {
		t.Fatalf("fresh persistence attempts=%d", race.writes)
	}
	b4AssertMutationPositive(t, store, task, row, before, after, err, queue)
}

func b4AssertMutationPositive(t *testing.T, store *sqlite.SQLiteStore, task *model.Task, row b4MutationRow, before []string, after *model.Task, err error, queue bool) {
	t.Helper()
	if err != nil || after == nil {
		t.Fatalf("fresh write: %+v %v", after, err)
	}
	if after.Status != row.status || after.Description != task.Description || after.AssignedTo != task.AssignedTo || after.UpdatedAt.Equal(task.UpdatedAt) {
		t.Fatalf("fresh field effects: %+v", after)
	}
	if row.data {
		if after.Title != "B4 requested title" || !reflect.DeepEqual(before, b4MutationEffects(t, store, task.ID)) {
			t.Fatalf("data write or audit effects: %+v", after)
		}
		return
	}
	if !row.raw && (after.ClaimedBy != "" || after.ClaimedAt != nil) {
		t.Fatalf("claim not cleared: %+v", after)
	}
	if row.raw && after.ClaimedBy != "owner" {
		t.Fatalf("raw claim changed: %+v", after)
	}
	history := b4ServiceHistory(t, store, task.ID)
	if len(history) != 3 || history[2].ChangedBy != model.SystemAgentID || history[2].Reason != "B4 mutation" {
		t.Fatalf("fresh history: %+v", history)
	}
	if row.status == model.TaskStatusCompleted && after.CompletedAt == nil {
		t.Fatal("missing completion timestamp")
	}
	b4AssertPauseEffects(t, store, task.ID, row, queue)
}

func b4MutationQueue(t *testing.T, store *sqlite.SQLiteStore, id string) {
	t.Helper()
	if _, err := store.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status) VALUES(?,?,?,'pending')`, "B4 queue", id, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
}

func b4AssertPauseEffects(t *testing.T, store *sqlite.SQLiteStore, id string, row b4MutationRow, queue bool) {
	t.Helper()
	if queue {
		var status string
		if err := store.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, id).Scan(&status); err != nil {
			t.Fatal(err)
		}
		want := "pending"
		if row.atomic {
			want = "failed"
		}
		if status != want {
			t.Fatalf("queue=%s want=%s", status, want)
		}
	}
	pending, err := store.ListPendingEscalations(context.Background(), "", 100)
	want := 0
	if row.pending {
		want = 1
	}
	if err != nil || len(pending) != want {
		t.Fatalf("outbox=%+v err=%v want=%d", pending, err, want)
	}
}

// Capture whole audit/queue/outbox rows, not just counts, to detect replacements.
// Agent registration may precede shared Claim CAS, but completed counters cannot.
func b4MutationEffects(t *testing.T, store *sqlite.SQLiteStore, id string) []string {
	t.Helper()
	queries := []string{
		`SELECT * FROM task_status_log WHERE task_id=? ORDER BY id`,
		`SELECT * FROM work_logs WHERE task_id=? ORDER BY id`,
		`SELECT * FROM task_progress WHERE task_id=? ORDER BY id`,
		`SELECT * FROM task_queue WHERE task_id=? ORDER BY id`,
		`SELECT * FROM pending_escalations WHERE task_id=? ORDER BY pause_id`,
		`SELECT COALESCE(SUM(tasks_completed),0) FROM agents WHERE ?<>''`,
	}
	out := make([]string, 0, len(queries))
	for _, query := range queries {
		out = append(out, b4MutationQuery(t, store, query, id))
	}
	return out
}

func b4MutationQuery(t *testing.T, store *sqlite.SQLiteStore, query, id string) string {
	t.Helper()
	rows, err := store.DB().Query(query, id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	result := [][]any{}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		for i, v := range values {
			if bytes, ok := v.([]byte); ok {
				values[i] = string(bytes)
			}
		}
		result = append(result, values)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestB4TaskMutationConflict_Release(t *testing.T) {
	b4SupplementaryMutation(t, "release")
}
func TestB4TaskMutationConflict_RepairZombie(t *testing.T) {
	b4SupplementaryMutation(t, "repair")
}
func TestB4TaskMutationConflict_AdoptRedispatchClaim(t *testing.T) {
	b4SupplementaryMutation(t, "adopt")
}
func TestB4TaskMutationConflict_ReconcileRemoteLifecycle(t *testing.T) {
	b4SupplementaryMutation(t, "remote")
}
func TestB4TaskMutationConflict_ClaimComplete(t *testing.T) {
	t.Run("Claim", func(t *testing.T) { b4SupplementaryMutation(t, "claim") })
	t.Run("Complete", func(t *testing.T) { b4SupplementaryMutation(t, "complete") })
}

func b4SupplementaryMutation(t *testing.T, operation string) {
	t.Helper()
	for _, conflict := range []bool{true, false} {
		t.Run(map[bool]string{true: "intervening_after_snapshot", false: "fresh_positive_control"}[conflict], func(t *testing.T) {
			ctx := context.Background()
			base, store, task := b4ServiceFixture(t)
			if operation == "adopt" {
				var err error
				task, err = base.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Force: true, ClaimedBy: daemonproto.RedispatchClaimant})
				if err != nil {
					t.Fatal(err)
				}
			} else if operation != "claim" && operation != "remote" {
				task = b4ServiceOwned(t, base, task, "owner")
			}
			if operation == "remote" {
				task = prepareCheckedB5Task(t, base, store, task.ID)
			}
			if operation == "complete" {
				enterCheckedWorkForTest(t, base, task.ID)
				task = b4ServiceGet(t, store, task.ID)
			}
			if operation == "repair" {
				if _, err := store.DB().Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
					t.Fatal(err)
				}
				if _, err := store.DB().Exec(`UPDATE tasks SET claimed_by='',claimed_at=NULL WHERE id=?`, task.ID); err != nil {
					t.Fatal(err)
				}
				task = b4ServiceGet(t, store, task.ID)
			}
			before := b4MutationEffects(t, store, task.ID)
			race := &b4MutationRace{SQLiteStore: store, armed: conflict}
			racedStore := storage.Store(race)
			if operation == "repair" {
				racedStore = &b4RepairRace{b4MutationRace: race, t: t}
			}
			svc := NewTaskService(DepsFromFullStore(racedStore), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(racedStore, "")))
			var err error
			switch operation {
			case "release":
				_, err = svc.Release(ctx, task.ID, "owner", "release")
			case "repair":
				_, err = svc.RepairZombie(ctx, task.ID, taskpolicy.CoordinatorAgentID, "repair")
			case "adopt":
				var adopted bool
				adopted, err = svc.AdoptRedispatchClaim(ctx, task.ID, "next-owner", "adopt")
				if !conflict && !adopted {
					t.Fatalf("positive adoption=%v err=%v", adopted, err)
				}
			case "remote":
				_, err = svc.ReconcileRemoteLifecycle(ctx, task.ID, RemoteLifecycleTarget{Status: model.TaskStatusCompleted, Actor: "remote-owner"}, taskpolicy.CoordinatorAgentID, RemoteLifecycleMetadata{Reason: "remote"})
			case "claim":
				_, err = svc.Claim(ctx, task.ID, "new-owner")
			case "complete":
				_, err = svc.Complete(ctx, task.ID, "owner", "complete")
			default:
				t.Fatalf("unknown supplementary operation %s", operation)
			}
			b4AssertSupplementary(t, store, task, race, before, err, conflict)
		})
	}
}

type b4RepairRace struct {
	*b4MutationRace
	t *testing.T
}

func (s *b4RepairRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	armed := s.armed
	row, err := s.b4MutationRace.GetTask(ctx, id)
	if armed && err == nil {
		s.winnerEffects = b4MutationEffects(s.t, s.SQLiteStore, id)
	}
	return row, err
}

func b4AssertSupplementary(t *testing.T, store *sqlite.SQLiteStore, task *model.Task, race *b4MutationRace, before []string, err error, conflict bool) {
	t.Helper()
	if conflict {
		if !errors.Is(err, model.ErrConflict) || race.winner == nil {
			t.Fatalf("conflict=%v winner=%+v", err, race.winner)
		}
		b4ServiceSame(t, race.winner, b4ServiceGet(t, store, task.ID))
		if race.winnerEffects != nil {
			before = race.winnerEffects
		}
		if !reflect.DeepEqual(before, b4MutationEffects(t, store, task.ID)) {
			t.Fatal("refused supplementary mutation wrote audit or completion effects")
		}
		return
	}
	after := b4ServiceGet(t, store, task.ID)
	if err != nil || after.UpdatedAt.Equal(task.UpdatedAt) || after.Description != task.Description {
		t.Fatalf("positive write: err=%v after=%+v", err, after)
	}
}

// An intervening write joins the valid ambient transaction. Returning nil from
// the fixture callback commits that winner after the lifecycle CAS was refused.
type b4MutationTxRace struct {
	storage.Store
	armed  bool
	winner *model.Task
}

func (s *b4MutationTxRace) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.Store.GetTask(ctx, id)
	if err == nil && s.armed {
		s.armed = false
		marker := "B4 transaction winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
	}
	return row, err
}

func TestB4TaskMutationConflict_ReclaimCompletionLockClaim(t *testing.T) {
	for _, conflict := range []bool{true, false} {
		t.Run(map[bool]string{true: "intervening_after_snapshot", false: "fresh_positive_control"}[conflict], func(t *testing.T) {
			ctx := context.Background()
			svc, store, task := b4ServiceFixture(t)
			task = b4ServiceOwned(t, svc, task, "retired-holder")
			before := b4MutationEffects(t, store, task.ID)
			var race *b4MutationTxRace
			var refusal error
			if err := store.WithTx(ctx, func(tx storage.Store) error {
				race = &b4MutationTxRace{Store: tx, armed: conflict}
				refusal = svc.InTransaction(race).ReclaimCompletionLockClaim(ctx, task.ID, "retired-holder", "locker")
				if conflict && !errors.Is(refusal, model.ErrConflict) {
					return fmt.Errorf("want lock handoff conflict: %w", refusal)
				}
				if !conflict {
					return refusal
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if conflict {
				if race.winner == nil {
					t.Fatal("missing transaction winner")
				}
				b4ServiceSame(t, race.winner, b4ServiceGet(t, store, task.ID))
				if !reflect.DeepEqual(before, b4MutationEffects(t, store, task.ID)) {
					t.Fatal("refused lock handoff wrote audit")
				}
			} else if after := b4ServiceGet(t, store, task.ID); after.ClaimedBy != "locker" || after.AssignedTo != "locker" {
				t.Fatalf("lock handoff=%+v", after)
			}
		})
	}
}

func TestB4TaskMutationConflict_BeginDispatchedWork(t *testing.T) {
	ctx := t.Context()
	svc, store, task := b4ServiceFixture(t)
	task = b4ServiceOwned(t, svc, task, "owner")
	before := b4MutationEffects(t, store, task.ID)
	var race *b4MutationTxRace
	if err := store.WithTx(ctx, func(tx storage.Store) error {
		race = &b4MutationTxRace{Store: tx, armed: true}
		err := svc.InTransaction(race).BeginDispatchedWork(ctx, task.ID, "owner", "acquisition")
		if !errors.Is(err, model.ErrConflict) {
			return fmt.Errorf("want dispatch work entry conflict, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if race.winner == nil {
		t.Fatal("missing transaction winner")
	}
	b4ServiceSame(t, race.winner, b4ServiceGet(t, store, task.ID))
	if !reflect.DeepEqual(before, b4MutationEffects(t, store, task.ID)) {
		t.Fatal("refused run admission wrote lifecycle evidence")
	}
}

func TestB4TaskMutationConflict_EnterWorkflowState(t *testing.T) {
	for _, conflict := range []bool{true, false} {
		t.Run(map[bool]string{true: "intervening_after_snapshot", false: "fresh_positive_control"}[conflict], func(t *testing.T) {
			ctx := context.Background()
			base, store, task := b4ServiceFixture(t)
			task = b4ServiceOwned(t, base, task, "owner")
			before := b4MutationEffects(t, store, task.ID)
			race := &b4MutationRace{SQLiteStore: store}
			def := &process.ProcessDefinition{Name: "B4 workflow", Initial: "working", States: map[string]process.State{"working": {Name: "working", ExecutorAction: "execute"}}, Transitions: map[string][]string{}}
			checks := 0
			svc := NewTaskService(DepsFromFullStore(race), WithWorkflowStateDefinitions(fakePrerequisiteProcessDefinitionLookup{definition: def}), WithPreconditionEvaluator(func(ctx context.Context, row *model.Task, _, _ model.TaskStatus) error {
				checks++
				if conflict {
					return race.intervene(ctx, row)
				}
				return nil
			}))
			err := svc.EnterWorkflowState(ctx, task.ID, "owner", "", "working")
			if checks != 1 {
				t.Fatalf("workflow policy checks=%d", checks)
			}
			b4AssertSupplementary(t, store, task, race, before, err, conflict)
			if !conflict {
				after := b4ServiceGet(t, store, task.ID)
				progress, e := store.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
				if e != nil || after.Status != model.TaskStatusInProgress || len(progress) != 1 {
					t.Fatalf("workflow row=%+v receipt=%+v err=%v", after, progress, e)
				}
			}
		})
	}
}

func TestB4TaskMutationConflict_ReclaimSkipsConflict(t *testing.T) {
	ctx := context.Background()
	base, store, task := b4ServiceFixture(t)
	task = b4ServiceOwned(t, base, task, "owner")
	if _, err := store.DB().Exec(`UPDATE tasks SET claimed_at=? WHERE id=?`, timefmt.Format(time.Now().Add(-2*time.Hour)), task.ID); err != nil {
		t.Fatal(err)
	}
	before := b4MutationEffects(t, store, task.ID)
	race := &b4ReclaimRace{SQLiteStore: store}
	svc := NewTaskService(DepsFromFullStore(race), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(race, "")))
	n, err := svc.ReclaimTimedOutTasks(ctx, time.Hour)
	if err != nil || n != 0 || race.winner == nil {
		t.Fatalf("reclaim must skip conflict: n=%d err=%v winner=%+v", n, err, race.winner)
	}
	b4ServiceSame(t, race.winner, b4ServiceGet(t, store, task.ID))
	if !reflect.DeepEqual(before, b4MutationEffects(t, store, task.ID)) {
		t.Fatal("conflicted reclaim wrote audit")
	}
}

func TestB4TaskMutationConflict_AtomicSameStatus(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(fmt.Sprintf("skip_audit_%v", skip), func(t *testing.T) {
			ctx := context.Background()
			base, store, task := b4ServiceFixture(t)
			task = b4ServiceWorking(t, base, task)
			svc := NewTaskService(DepsFromFullStore(store), WithEscalationPauseStore(store))
			task, err := svc.PauseTask(ctx, task.ID, TaskPauseCommand{Reason: "first"})
			if err != nil {
				t.Fatal(err)
			}
			b4MutationQueue(t, store, task.ID)
			history := b4ServiceHistory(t, store, task.ID)
			pending := &storage.PendingEscalation{PauseID: "B4 same status", TaskID: task.ID, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: json.RawMessage(`{"event":"same"}`), CreatedAt: time.Now()}
			after, err := svc.PauseTaskWithEscalation(ctx, task.ID, TaskPauseEscalationCommand{Reason: "again", ExpectedUpdatedAt: &task.UpdatedAt, SkipAudit: skip, Pending: pending})
			if err != nil || after.Status != task.Status || after.UpdatedAt.Equal(task.UpdatedAt) {
				t.Fatalf("same status=%+v err=%v", after, err)
			}
			if !reflect.DeepEqual(history, b4ServiceHistory(t, store, task.ID)) {
				t.Fatal("same-status pause fabricated history")
			}
			b4AssertPauseEffects(t, store, task.ID, b4MutationRow{atomic: true, pending: true}, true)
		})
	}
}

func b4ServiceWorking(t *testing.T, svc *TaskService, task *model.Task) *model.Task {
	t.Helper()
	task = b4ServiceOwned(t, svc, task, "owner")
	working, err := svc.TransitionTask(context.Background(), task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "B4 working"})
	if err != nil {
		t.Fatal(err)
	}
	return working
}

func b4AssertMutationConflict(t *testing.T, store *sqlite.SQLiteStore, task *model.Task, race *b4MutationRace, before []string, after *model.Task, err error) {
	t.Helper()
	if !errors.Is(err, model.ErrConflict) || race.winner == nil {
		t.Fatalf("want ErrConflict and winning write; result=%+v err=%v winner=%+v", after, err, race.winner)
	}
	b4ServiceSame(t, race.winner, b4ServiceGet(t, store, task.ID))
	if got := b4MutationEffects(t, store, task.ID); !reflect.DeepEqual(before, got) {
		t.Fatalf("refused mutation had side effects: before=%v after=%v", before, got)
	}
	if race.auditWrites != 0 {
		t.Fatalf("audit attempted after refusal: %d", race.auditWrites)
	}
}

func (s *b4MutationRace) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	s.writes++
	return s.SQLiteStore.UpdateTask(ctx, id, p)
}
func (s *b4MutationRace) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return s.SQLiteStore.UpdateTaskLifecycle(ctx, id, p)
}
func (s *b4MutationRace) UpdateTaskLifecycleWithAudit(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	s.writes++
	return s.SQLiteStore.UpdateTaskLifecycleWithAudit(ctx, id, p)
}
func (s *b4MutationRace) PauseForEscalation(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, pending *storage.PendingEscalation) (*model.Task, error) {
	s.writes++
	return s.SQLiteStore.PauseForEscalation(ctx, id, p, pending)
}
func (s *b4MutationRace) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	s.auditWrites++
	return s.SQLiteStore.CreateStatusTransition(ctx, p)
}
func (s *b4MutationRace) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	s.auditWrites++
	return s.SQLiteStore.CreateWorkLog(ctx, p)
}
func (s *b4MutationRace) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	s.auditWrites++
	return s.SQLiteStore.CreateTaskProgress(ctx, p)
}
