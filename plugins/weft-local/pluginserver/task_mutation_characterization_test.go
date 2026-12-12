package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

// These fixtures are local to this new file; other lanes own existing fixtures.
func b4BridgeFixture(t *testing.T) (*service.TaskService, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	s, err := sqlite.New(filepath.Join(root, "B4.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	project, err := s.CreateProject(context.Background(), model.CreateProject{Name: "B4 bridge"})
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewTaskService(service.DepsFromFullStore(s))
	task, err := svc.Create(context.Background(), model.CreateTask{ProjectID: project.ID, Title: "B4 original", AssignedTo: "durable-owner"}, service.WithoutDefaultBacklogResolution())
	if err != nil {
		t.Fatal(err)
	}
	return svc, s, task
}
func b4BridgeGet(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	row, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}
func b4BridgeSame(t *testing.T, a, b *model.Task) {
	t.Helper()
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("row changed: before=%+v after=%+v", a, b)
	}
}
func b4BridgeRaw(t *testing.T, data map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func b4BridgeQueue(t *testing.T, s *sqlite.SQLiteStore, id string) {
	t.Helper()
	leaser := sqlite.NewSQLiteTaskLeaser(s.DB(), "worker", []string{"codex", "engine"})
	if err := leaser.Enqueue(context.Background(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: id, RawPayload: json.RawMessage(`{"prompt":"B4","required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
}
func b4BridgeQueueStatus(t *testing.T, s *sqlite.SQLiteStore, id string) string {
	t.Helper()
	var status string
	if err := s.DB().QueryRow(`SELECT status FROM task_queue WHERE task_id=?`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}
func b4BridgePending(t *testing.T, id string) *storage.PendingEscalation {
	t.Helper()
	return &storage.PendingEscalation{PauseID: "B4-pending", TaskID: id, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: json.RawMessage(`{"event":"B4"}`), CreatedAt: time.Now()}
}
func b4BridgeHistory(t *testing.T, s *sqlite.SQLiteStore, id string) []model.StatusTransition {
	t.Helper()
	rows, err := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

type b4HistoryEntry struct {
	TaskID    string `json:"task_id"`
	From      string `json:"old_status"`
	To        string `json:"new_status"`
	Actor     string `json:"changed_by"`
	Timestamp string `json:"changed_at"`
	Reason    string `json:"change_reason"`
}

func b4WorkerHistory(t *testing.T, r *Registry, id string) []b4HistoryEntry {
	t.Helper()
	raw, err := r.HandleRequest(t.Context(), "history", "tasks", "list_status_history", b4BridgeRaw(t, map[string]any{"task_id": id}))
	if err != nil {
		t.Fatal(err)
	}
	var response struct {
		History []b4HistoryEntry `json:"history"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	return response.History
}

func TestB4Characterization_WorkerTaskUpdater(t *testing.T) {
	ctx := context.Background()
	t.Run("neutral_progress_and_strict_completion", func(t *testing.T) {
		svc, s, task := b4BridgeFixture(t)
		owned, err := svc.Claim(ctx, task.ID, "worker")
		if err != nil {
			t.Fatal(err)
		}
		u := &workerUpdater{taskSvc: svc, workerID: "worker"}
		if err := u.LogProgress(ctx, task.ID, 47, "exact progress"); err != nil {
			t.Fatal(err)
		}
		b4BridgeSame(t, owned, b4BridgeGet(t, s, task.ID))
		progress, err := s.ListTaskProgress(ctx, storage.TaskProgressFilter{TaskID: task.ID})
		if err != nil || len(progress) != 1 || progress[0].Percentage != 47 || progress[0].Notes != "exact progress" {
			t.Fatalf("progress=%+v err=%v", progress, err)
		}
		foreign := &workerUpdater{taskSvc: svc, workerID: "foreign"}
		if err := foreign.CompleteTask(ctx, task.ID, "stolen"); !errors.Is(err, model.ErrForbidden) {
			t.Fatalf("foreign completion=%v", err)
		}
		b4BridgeSame(t, owned, b4BridgeGet(t, s, task.ID))
		if _, err := svc.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress, ChangedBy: "worker"}); err != nil {
			t.Fatal(err)
		}
		if err := u.CompleteTask(ctx, task.ID, "exact summary"); err != nil {
			t.Fatal(err)
		}
		done := b4BridgeGet(t, s, task.ID)
		if done.Status != model.TaskStatusCompleted || done.AssignedTo != "worker" || done.ClaimedBy != "" || done.ClaimedAt != nil || done.CompletedAt == nil {
			t.Fatalf("completion=%+v", done)
		}
		rows := b4BridgeHistory(t, s, task.ID)
		last := rows[len(rows)-1]
		if last.ChangedBy != "worker" || last.Reason != "exact summary" {
			t.Fatalf("audit=%+v", last)
		}
	})
	for _, mode := range []string{"fail", "pause_interactive", "pause_atomic", "pause_pending"} {
		t.Run(mode, func(t *testing.T) {
			base, s, task := b4BridgeFixture(t)
			owned, err := base.Claim(ctx, task.ID, "prior-owner")
			if err != nil {
				t.Fatal(err)
			}
			b4BridgeQueue(t, s, task.ID)
			plugin, err := weftlocal.New("", weftlocal.WithStore(s), weftlocal.WithProjectRoot(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			registry := NewRegistry()
			RegisterPluginHandlers(registry, plugin)
			beforeHistory := b4WorkerHistory(t, registry, task.ID)
			checks := 0
			opts := []service.TaskServiceOption{service.WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
				checks++
				return model.ErrForbidden
			})}
			atomic := mode == "pause_atomic" || mode == "pause_pending"
			if atomic {
				opts = append(opts, service.WithEscalationPauseStore(s))
			}
			svc := service.NewTaskService(service.DepsFromFullStore(s), opts...)
			u := &workerUpdater{taskSvc: svc, workerID: "worker"}
			if mode == "pause_pending" {
				u.pending = b4BridgePending(t, task.ID)
			}
			if mode == "fail" {
				err = u.FailTask(ctx, task.ID, "exact failure")
			} else {
				err = u.PauseTask(ctx, task.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			after := b4BridgeGet(t, s, task.ID)
			want := model.TaskStatusEscalated
			if mode == "fail" {
				want = model.TaskStatusBlocked
			}
			if checks != 0 || after.Status != want || after.ClaimedBy != "" || after.ClaimedAt != nil || after.AssignedTo != owned.AssignedTo || after.CompletedAt != nil {
				t.Fatalf("force mapping checks=%d row=%+v", checks, after)
			}
			queueWant := "pending"
			if atomic {
				queueWant = "failed"
			}
			if got := b4BridgeQueueStatus(t, s, task.ID); got != queueWant {
				t.Fatalf("queue=%s want=%s", got, queueWant)
			}
			var edges []b4HistoryEntry
			for _, entry := range b4WorkerHistory(t, registry, task.ID) {
				if entry.TaskID == task.ID && entry.From == string(owned.Status) && entry.To == string(want) && !slices.Contains(beforeHistory, entry) {
					edges = append(edges, entry)
				}
			}
			if len(edges) != 1 {
				t.Fatalf("want one new %s -> %s history edge, got %+v", owned.Status, want, edges)
			}
			reason := "worker escalated local queue task"
			if mode == "fail" {
				reason = "exact failure"
			}
			if edge := edges[0]; edge.Actor != u.workerID || edge.Reason != reason {
				t.Fatalf("history actor=%q reason=%q, want actor=%q reason=%q", edge.Actor, edge.Reason, u.workerID, reason)
			}
			pending, e := s.ListPendingEscalations(ctx, "", 10)
			if e != nil {
				t.Fatal(e)
			}
			count := 0
			if mode == "pause_pending" {
				count = 1
			}
			if len(pending) != count {
				t.Fatalf("intents=%+v", pending)
			}
		})
	}
}

func TestRetiredDaemonFailAndPauseRefusal(t *testing.T) {
	b := &daemonLifecycleBackend{}
	for _, tc := range []struct {
		name   string
		call   func(context.Context, json.RawMessage) (json.RawMessage, error)
		params json.RawMessage
	}{
		{"fail", b.handleFail, json.RawMessage(`{"task_id":"task","reason":"daemon failure"}`)},
		{"pause", b.handlePause, json.RawMessage(`{"task_id":"task"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := tc.call(t.Context(), tc.params)
			var refused *transport.ProtocolError
			if raw != nil || !errors.As(err, &refused) || refused.Code != "METHOD_NOT_SUPPORTED" || refused.ErrorKind() != daemonproto.ErrorKindLifecycleRequired {
				t.Fatalf("want lifecycle-required refusal, got response=%s err=%v", raw, err)
			}
		})
	}
}

func TestB4Characterization_DaemonMutationBridges(t *testing.T) {
	ctx := context.Background()
	t.Run("redispatch_reopen_restore_and_decode", func(t *testing.T) {
		svc, s, task := b4BridgeFixture(t)
		if _, err := svc.EscalateTask(ctx, task.ID, service.TaskClaimClearIntent{Reason: "setup", Force: true}); err != nil {
			t.Fatal(err)
		}
		checks := 0
		guarded := service.NewTaskService(service.DepsFromFullStore(s), service.WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
			checks++
			return model.ErrForbidden
		}))
		b := &daemonDispatchMCPBackend{taskSvc: guarded}
		if _, err := b.handleTaskReopenForRedispatch(ctx, json.RawMessage(`{"task_id":17}`)); err == nil {
			t.Fatal("malformed task id admitted")
		}
		before := b4BridgeGet(t, s, task.ID)
		if _, err := b.handleTaskReopenForRedispatch(ctx, b4BridgeRaw(t, map[string]any{"task_id": task.ID})); err == nil {
			t.Fatal("missing claimant admitted")
		}
		b4BridgeSame(t, before, b4BridgeGet(t, s, task.ID))
		raw, err := b.handleTaskReopenForRedispatch(ctx, b4BridgeRaw(t, map[string]any{"task_id": task.ID, "claimant": " reopened-owner ", "reason": "redispatch"}))
		var pe *transport.ProtocolError
		if raw != nil || !errors.As(err, &pe) || pe.Code != "METHOD_NOT_SUPPORTED" {
			t.Fatalf("retired reopen response=%s err=%v", raw, err)
		}
		b4BridgeSame(t, before, b4BridgeGet(t, s, task.ID))
		raw, err = b.handleTaskRestoreEscalated(ctx, b4BridgeRaw(t, map[string]any{"task_id": task.ID, "reason": "restore"}))
		if raw != nil || !errors.As(err, &pe) || pe.Code != "METHOD_NOT_SUPPORTED" {
			t.Fatalf("retired restore response=%s err=%v", raw, err)
		}
		b4BridgeSame(t, before, b4BridgeGet(t, s, task.ID))
		if checks != 0 {
			t.Fatalf("retired methods invoked policy: %d", checks)
		}
	})
	for _, operation := range []string{"progress", "complete", "release"} {
		t.Run("lifecycle/"+operation, func(t *testing.T) {
			svc, s, task := b4BridgeFixture(t)
			owned, err := svc.Claim(ctx, task.ID, lifecycleAgentID)
			if err != nil {
				t.Fatal(err)
			}
			b4BridgeQueue(t, s, task.ID)
			b := &daemonLifecycleBackend{store: s, taskSvc: svc, taskStore: s}
			call := map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){"progress": b.handleLogProgress, "complete": b.handleComplete, "release": b.handleReleaseClaim}[operation]
			params := map[string]any{"task_id": task.ID}
			switch operation {
			case "progress":
				params["percentage"] = 32
				params["notes"] = "daemon progress"
			case "complete":
				params["summary"] = "daemon summary"
			}
			raw, err := call(ctx, b4BridgeRaw(t, params))
			if operation == "release" {
				// Scheduler orphan recovery must now defer to the pending pool hold;
				// ordinary worker/tool claim adapters remain characterized below.
				if err == nil || !strings.Contains(err.Error(), "another execution hold") {
					t.Fatalf("scheduler released pool-held claim: %v", err)
				}
				b4BridgeSame(t, owned, b4BridgeGet(t, s, task.ID))
				if b4BridgeQueueStatus(t, s, task.ID) != "pending" {
					t.Fatal("recovery changed pool reservation")
				}
				return
			}
			var refused *transport.ProtocolError
			if raw != nil || !errors.As(err, &refused) || refused.Code != "METHOD_NOT_SUPPORTED" {
				t.Fatalf("retired lifecycle admitted response=%s err=%v", raw, err)
			}
			b4BridgeSame(t, owned, b4BridgeGet(t, s, task.ID))
			if b4BridgeQueueStatus(t, s, task.ID) != "pending" {
				t.Fatal("retired lifecycle changed pool reservation")
			}

			if _, err := call(ctx, json.RawMessage(`{"task_id":""}`)); err == nil {
				t.Fatal("empty id admitted")
			}
		})
	}
	for _, policy := range []claimOwnerPolicy{fixedOwner, currentOwner} {
		t.Run(map[claimOwnerPolicy]string{fixedOwner: "fixed_owner", currentOwner: "current_owner"}[policy], func(t *testing.T) {
			svc, s, task := b4BridgeFixture(t)
			a := newTaskClaimAdapter(svc, policy, "worker", "adapter release")
			if err := a.Claim(ctx, task.ID, "caller"); err != nil {
				t.Fatal(err)
			}
			owner := "worker"
			if policy == currentOwner {
				owner = "caller"
			}
			owned := b4BridgeGet(t, s, task.ID)
			if owned.ClaimedBy != owner {
				t.Fatalf("adapter owner=%+v", owned)
			}
			wrong := newTaskClaimAdapter(svc, fixedOwner, "foreign", "release")
			if err := wrong.Release(ctx, task.ID); !errors.Is(err, model.ErrForbidden) {
				t.Fatalf("fixed owner release=%v", err)
			}
			if err := a.Release(ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			before := b4BridgeGet(t, s, task.ID)
			if err := a.Release(ctx, task.ID); err != nil {
				t.Fatal(err)
			}
			b4BridgeSame(t, before, b4BridgeGet(t, s, task.ID))
			checks := 0
			a.taskSvc = service.NewTaskService(service.DepsFromFullStore(s), service.WithPreconditionEvaluator(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
				checks++
				return model.ErrForbidden
			}))
			if err := a.MarkFailed(ctx, task.ID, "adapter failure"); err != nil {
				t.Fatal(err)
			}
			if checks != 0 {
				t.Fatalf("claim adapter force lost: checks=%d", checks)
			}
			if b4BridgeGet(t, s, task.ID).Status != model.TaskStatusBlocked {
				t.Fatal("MarkFailed not applied")
			}
		})
	}
}

type b4BridgeRaceStore struct {
	*sqlite.SQLiteStore
	armed  bool
	winner *model.Task
}

func (s *b4BridgeRaceStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.armed {
		s.armed = false
		marker := "B4 bridge winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}
func b4BridgeCounts(t *testing.T, s *sqlite.SQLiteStore) []int {
	t.Helper()
	var result []int
	for _, table := range []string{"task_status_log", "work_logs", "task_progress", "pending_escalations"} {
		var n int
		if err := s.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		result = append(result, n)
	}
	return result
}

func TestB4Characterization_WorkerBridgeStaleSnapshot(t *testing.T) {
	for _, mode := range []string{"fail", "pause_interactive", "pause_atomic", "pause_pending", "complete"} {
		t.Run(mode, func(t *testing.T) {
			base, s, task := b4BridgeFixture(t)
			ctx := context.Background()
			if _, err := base.Claim(ctx, task.ID, "worker"); err != nil {
				t.Fatal(err)
			}
			b4BridgeQueue(t, s, task.ID)
			counts := b4BridgeCounts(t, s)
			agent, err := s.GetAgent(ctx, "worker")
			if err != nil {
				t.Fatal(err)
			}
			wrap := &b4BridgeRaceStore{SQLiteStore: s, armed: true}
			opts := []service.TaskServiceOption{service.WithCompletionDefinitions(service.NewWorkflowProcessDefinitionLookup(wrap, ""))}
			if mode == "pause_atomic" || mode == "pause_pending" {
				opts = append(opts, service.WithEscalationPauseStore(wrap))
			}
			u := &workerUpdater{taskSvc: service.NewTaskService(service.DepsFromFullStore(wrap), opts...), workerID: "worker"}
			if mode == "pause_pending" {
				u.pending = b4BridgePending(t, task.ID)
			}
			switch mode {
			case "fail":
				err = u.FailTask(ctx, task.ID, "loser")
			case "complete":
				err = u.CompleteTask(ctx, task.ID, "loser")
			default:
				err = u.PauseTask(ctx, task.ID)
			}
			if !errors.Is(err, model.ErrConflict) || wrap.winner == nil {
				t.Fatalf("stale: %v winner=%+v", err, wrap.winner)
			}
			b4BridgeSame(t, wrap.winner, b4BridgeGet(t, s, task.ID))
			if got := b4BridgeCounts(t, s); !reflect.DeepEqual(counts, got) {
				t.Fatalf("effects before=%v after=%v", counts, got)
			}
			if b4BridgeQueueStatus(t, s, task.ID) != "pending" {
				t.Fatal("conflict terminalized queue")
			}
			afterAgent, e := s.GetAgent(ctx, "worker")
			if e != nil || !reflect.DeepEqual(agent, afterAgent) {
				t.Fatalf("agent before=%+v after=%+v err=%v", agent, afterAgent, e)
			}
			if err != nil && strings.Contains(err.Error(), "INVALID_PARAMS") {
				t.Fatalf("unrelated refusal: %v", err)
			}
		})
	}
}
