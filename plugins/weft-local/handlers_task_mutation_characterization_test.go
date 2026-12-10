package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func b4HandlerStore(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	s, err := sqlite.New(filepath.Join(root, "characterization.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func b4HandlerPlugin(t *testing.T, s storage.Store, options ...Option) *Plugin {
	t.Helper()
	options = append([]Option{WithStore(s), WithProjectRoot(t.TempDir())}, options...)
	p, err := New("", options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func b4HandlerTask(t *testing.T, s *sqlite.SQLiteStore, status model.TaskStatus) *model.Task {
	t.Helper()
	ctx := context.Background()
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "B4 handler"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := s.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "B4 release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "original", Description: "description", AcceptanceCriteria: "criteria", Priority: "medium", AssignedTo: "durable-owner", EstimatedHours: 3, Status: string(status)})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func b4HandlerGet(t *testing.T, s *sqlite.SQLiteStore, id string) *model.Task {
	t.Helper()
	row, err := s.GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func b4HandlerCall(t *testing.T, p *Plugin, data map[string]any) ([]byte, error) {
	t.Helper()
	return p.HandleRequest(context.Background(), "tasks", mustMarshal(t, data))
}

func b4HandlerUnchanged(t *testing.T, before, after *model.Task) {
	t.Helper()
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("row changed: before=%+v after=%+v", before, after)
	}
}

func TestB4Characterization_TaskUpdateFields(t *testing.T) {
	fields := []string{"name", "description", "acceptance_criteria", "priority", "assigned_agent", "release_id", "estimated_hours"}
	for _, field := range fields {
		for _, nested := range []bool{false, true} {
			for _, shape := range []string{"omitted", "null", "clear", "value", "top_precedence", "nested_fill"} {
				if !nested && (shape == "top_precedence" || shape == "nested_fill") {
					continue
				}
				t.Run(field+map[bool]string{true: "/nested", false: "/top"}[nested]+"/"+shape, func(t *testing.T) {
					s := b4HandlerStore(t)
					p := b4HandlerPlugin(t, s)
					before := b4HandlerTask(t, s, model.TaskStatusTodo)
					data := map[string]any{"action": "update", "task_id": before.ID}
					value := any("replacement")
					if field == "priority" {
						value = "high"
					}
					if field == "release_id" {
						replacement, err := s.CreateRelease(context.Background(), model.CreateRelease{ProjectID: before.ProjectID, Name: "replacement release", Status: "in_progress"})
						if err != nil {
							t.Fatal(err)
						}
						value = replacement.ID
					}
					if field == "estimated_hours" {
						value = float64(8)
					}
					payload := map[string]any{}
					switch shape {
					case "null":
						payload[field] = nil
					case "clear":
						if field == "estimated_hours" {
							payload[field] = float64(0)
						} else {
							payload[field] = ""
						}
					case "value", "top_precedence", "nested_fill":
						payload[field] = value
					}
					if nested {
						data["update_fields"] = payload
					} else {
						for k, v := range payload {
							data[k] = v
						}
					}
					if shape == "top_precedence" {
						if field == "estimated_hours" {
							data[field] = float64(6)
						} else {
							data[field] = beforeField(t, before, field)
						}
					}
					if shape == "nested_fill" {
						data[field] = nil
					}
					if field == "release_id" && (shape == "value" || shape == "nested_fill") {
						data["release_addition_approved_by"] = "fixture operator"
						data["release_addition_reason"] = "exercise release field routing"
					}
					_, err := b4HandlerCall(t, p, data)
					if shape == "clear" {
						switch field {
						case "priority", "name", "description", "acceptance_criteria":
							requireTextRefusal(t, err, field)
							b4HandlerUnchanged(t, before, b4HandlerGet(t, s, before.ID))
							return
						}
					}
					if err != nil {
						t.Fatal(err)
					}
					after := b4HandlerGet(t, s, before.ID)
					expected := *before
					expected.UpdatedAt = after.UpdatedAt
					want := beforeField(t, before, field)
					if shape == "clear" {
						want = payload[field]
					}
					if shape == "value" || shape == "nested_fill" {
						want = value
					}
					if shape == "top_precedence" {
						want = data[field]
					}
					setBeforeField(t, &expected, field, want)
					b4HandlerUnchanged(t, &expected, after)
				})
			}
		}
	}
	for _, tc := range []struct {
		name    string
		data    map[string]any
		status  model.TaskStatus
		invalid bool
	}{
		{"needs_design", map[string]any{"needs_design": true}, model.TaskStatusNeedsDesign, false},
		{"nested_needs_design", map[string]any{"update_fields": map[string]any{"needs_design": true}}, model.TaskStatusNeedsDesign, false},
		{"conflicting_status", map[string]any{"needs_design": true, "status": "todo"}, "", true},
		{"status_only", map[string]any{"status": "todo"}, model.TaskStatusTodo, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			tc.data["action"] = "update"
			tc.data["task_id"] = before.ID
			var req updateTaskParams
			if err := json.Unmarshal(mustMarshal(t, tc.data), &req); err != nil {
				t.Fatal(err)
			}
			_, err := p.handleTaskUpdate(context.Background(), req)
			after := b4HandlerGet(t, s, before.ID)
			if tc.invalid {
				if !errors.Is(err, model.ErrInvalid) {
					t.Fatalf("conflict: %v", err)
				}
				b4HandlerUnchanged(t, before, after)
				return
			}
			if err != nil || after.Status != tc.status || before.UpdatedAt.Equal(after.UpdatedAt) {
				t.Fatalf("err=%v before=%+v after=%+v", err, before, after)
			}
		})
	}
}

func beforeField(t *testing.T, row *model.Task, field string) any {
	t.Helper()
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	switch field {
	case "name":
		return row.Title
	case "assigned_agent":
		return row.AssignedTo
	default:
		return fields[field]
	}
}
func setBeforeField(t *testing.T, row *model.Task, field string, value any) {
	t.Helper()
	switch field {
	case "name":
		row.Title = value.(string)
	case "description":
		row.Description = value.(string)
	case "acceptance_criteria":
		row.AcceptanceCriteria = value.(string)
	case "priority":
		row.Priority = value.(string)
	case "assigned_agent":
		row.AssignedTo = value.(string)
	case "release_id":
		row.ReleaseID = value.(string)
	case "estimated_hours":
		row.EstimatedHours = value.(float64)
	default:
		t.Fatalf("unknown field %s", field)
	}
}

func TestB4Characterization_TaskUpdateForceAndDesignClear(t *testing.T) {
	for _, tc := range []struct {
		name              string
		from, to          model.TaskStatus
		force             bool
		actor, reason     string
		failAudit, refuse bool
	}{
		{name: "partial_application", from: model.TaskStatusTodo, to: model.TaskStatusCompleted, refuse: true},
		{name: "forced", from: model.TaskStatusTodo, to: model.TaskStatusCompleted, force: true},
		{name: "force_invalid_status", from: model.TaskStatusTodo, to: "nonexistent", force: true, refuse: true},
		{name: "force_owned_invariant", from: model.TaskStatusTodo, to: model.TaskStatusInProgress, force: true, refuse: true},
		{name: "clear_missing_pair", from: model.TaskStatusNeedsDesign, to: model.TaskStatusTodo, actor: "operator", refuse: true},
		{name: "clear_wrong_target", from: model.TaskStatusNeedsDesign, to: model.TaskStatusClaimed, actor: "operator", reason: "scope", refuse: true},
		{name: "clear", from: model.TaskStatusNeedsDesign, to: model.TaskStatusTodo, actor: " operator ", reason: " scope "},
		{name: "clear_audit_rollback", from: model.TaskStatusNeedsDesign, to: model.TaskStatusTodo, actor: "operator", reason: "scope", failAudit: true, refuse: true},
		{name: "best_effort_audit", from: model.TaskStatusTodo, to: model.TaskStatusBlocked, force: true, failAudit: true, refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, tc.from)
			if tc.name == "forced" {
				if _, err := p.services.entity.Tasks.Claim(t.Context(), before.ID, "caller"); err != nil {
					t.Fatal(err)
				}
				enterPluginCheckedWork(t, p, before.ID)
				before = b4HandlerGet(t, s, before.ID)
				tc.from = before.Status
			}

			if tc.failAudit {
				if _, err := s.DB().Exec(`CREATE TRIGGER b4_fail_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B4 audit failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			title := "data stage persisted"
			_, err := b4HandlerCall(t, p, map[string]any{"action": "update", "task_id": before.ID, "name": title, "status": string(tc.to), "force": tc.force, "agent_id": "caller", "design_cleared_by": tc.actor, "design_cleared_reason": tc.reason})
			if (err != nil) != tc.refuse {
				t.Fatalf("refuse=%v err=%v", tc.refuse, err)
			}
			after := b4HandlerGet(t, s, before.ID)
			if tc.refuse {
				b4HandlerUnchanged(t, before, after)
			} else if after.Title != title {
				t.Fatalf("data not applied: %+v", after)
			}
			want := tc.to
			if tc.refuse {
				want = tc.from
			}
			if after.Status != want {
				t.Fatalf("status=%s want=%s", after.Status, want)
			}
			history, e := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: before.ID})
			if e != nil {
				t.Fatal(e)
			}
			if tc.name == "clear" {
				if len(history) != 1 || history[0].ChangedBy != "operator" || !strings.Contains(history[0].Reason, taskaudit.DesignClearReasonPrefix) || !strings.Contains(history[0].Reason, "scope") {
					t.Fatalf("clear audit=%+v", history)
				}
			}
			if tc.failAudit && len(history) != 0 {
				t.Fatalf("history=%+v", history)
			}
		})
	}
	t.Run("clear_is_not_approval", func(t *testing.T) {
		s := b4HandlerStore(t)
		p := b4HandlerPlugin(t, s)
		task := b4HandlerTask(t, s, model.TaskStatusNeedsDesign)
		checks := 0
		p.services.entity.Tasks = service.NewTaskService(service.DepsFromFullStore(s), b5TestPolicy(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
			checks++
			return model.ErrForbidden
		}))
		_, err := b4HandlerCall(t, p, map[string]any{"action": "update", "task_id": task.ID, "status": "todo", "design_cleared_by": "operator", "design_cleared_reason": "scope"})
		if err == nil || checks != 1 || b4HandlerGet(t, s, task.ID).Status != model.TaskStatusNeedsDesign {
			t.Fatalf("clear bypassed evaluator: err=%v checks=%d", err, checks)
		}
		b4HandlerUnchanged(t, task, b4HandlerGet(t, s, task.ID))
	})
}

type b4HandlerRaceStore struct {
	*sqlite.SQLiteStore
	nth, reads      int
	winner          *model.Task
	evidenceFailure bool
}

func (s *b4HandlerRaceStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row, err := s.SQLiteStore.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	s.reads++
	if s.nth > 0 && s.reads == s.nth {
		marker := "intervening winner"
		s.winner, err = s.UpdateTask(ctx, id, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
		if err != nil {
			return nil, err
		}
	}
	return row, nil
}
func (s *b4HandlerRaceStore) GetDesignByTaskID(ctx context.Context, id string) (*model.Design, error) {
	if s.evidenceFailure {
		return nil, errors.New("B4 evidence read failed")
	}
	return s.SQLiteStore.GetDesignByTaskID(ctx, id)
}

func TestB4Characterization_TaskHandlerStaleSnapshot(t *testing.T) {
	t.Run("combined_snapshot", func(t *testing.T) {
		s := b4HandlerStore(t)
		wrap := &b4HandlerRaceStore{SQLiteStore: s}
		p := b4HandlerPlugin(t, wrap)
		task := b4HandlerTask(t, s, model.TaskStatusTodo)
		wrap.nth = 1
		_, err := b4HandlerCall(t, p, map[string]any{"action": "update", "task_id": task.ID, "name": "first stage", "status": "blocked", "force": true})
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "CONFLICT" || wrap.winner == nil {
			t.Fatalf("err=%v winner=%+v", err, wrap.winner)
		}
		b4HandlerUnchanged(t, wrap.winner, b4HandlerGet(t, s, task.ID))
		if wrap.winner.Title != task.Title {
			t.Fatal("speculative data escaped the combined transaction")
		}
		rows, e := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: task.ID})
		if e != nil || len(rows) != 0 {
			t.Fatalf("history=%+v err=%v", rows, e)
		}
	})
}

func TestB4Characterization_TaskHandlersClaimReleaseComplete(t *testing.T) {
	for _, name := range []string{"not_applicable", "match", "observe", "enforce", "waived", "evidence_failure", "ordinary_audit_failure", "waived_audit_failure"} {
		t.Run(name, func(t *testing.T) {
			s := b4HandlerStore(t)
			wrap := &b4HandlerRaceStore{SQLiteStore: s}
			var options []Option
			if name == "enforce" || strings.HasPrefix(name, "waived") {
				options = append(options, WithClaimAuthorshipEnforcement())
			}
			p := b4HandlerPlugin(t, wrap, options...)
			task := b4HandlerTask(t, s, model.TaskStatusTodo)
			id := task.ID
			if name != "not_applicable" && name != "ordinary_audit_failure" {
				id = seedApprovedDesign(t, p, s, task.ProjectID, "author")
			}
			if strings.Contains(name, "audit_failure") {
				if _, err := s.DB().Exec(`CREATE TRIGGER b4_claim_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B4 claim audit failure'); END`); err != nil {
					t.Fatal(err)
				}
			}
			before := b4HandlerGet(t, s, id)
			wrap.evidenceFailure = name == "evidence_failure"
			actor := "implementer"
			if name == "match" {
				actor = "author"
			}
			data := map[string]any{"action": "claim", "task_id": id, "agent_id": actor}
			if strings.HasPrefix(name, "waived") {
				data["design_cleared_by"] = " operator "
				data["design_cleared_reason"] = " incident "
			}
			raw, err := b4HandlerCall(t, p, data)
			after := b4HandlerGet(t, s, id)
			refused := name == "enforce" || name == "evidence_failure" || strings.Contains(name, "audit_failure")
			if (err != nil) != refused {
				t.Fatalf("err=%v raw=%s", err, raw)
			}
			if refused {
				b4HandlerUnchanged(t, before, after)
				return
			}
			if after.Status != model.TaskStatusClaimed || after.ClaimedBy != actor || after.AssignedTo != actor || after.ClaimedAt == nil {
				t.Fatalf("claim=%+v", after)
			}
			var response map[string]json.RawMessage
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			outcome := "MISMATCH"
			switch name {
			case "match":
				outcome = "MATCH"
			case "not_applicable", "ordinary_audit_failure":
				outcome = "NOT_APPLICABLE"
			case "waived":
				outcome = "WAIVED"
			}
			requireClaimWireSummary(t, response, outcome)
			if name == "waived" && (!strings.Contains(string(response["authorship"]), "operator") || !strings.Contains(string(response["authorship"]), "incident")) {
				t.Fatalf("waiver tuple=%s", raw)
			}
		})
	}
	t.Run("release_coordinator_and_empty_recovery", func(t *testing.T) {
		store := b4HandlerStore(t)
		p := b4HandlerPlugin(t, store)
		task := b4HandlerTask(t, store, model.TaskStatusTodo)
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"}); err != nil {
			t.Fatal(err)
		}
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "release", "task_id": task.ID, "agent_id": taskpolicy.CoordinatorAgentID, "reason": "operator recovery"}); err != nil {
			t.Fatal(err)
		}
		after := b4HandlerGet(t, store, task.ID)
		if after.Status != model.TaskStatusTodo || after.ClaimedBy != "" || after.ClaimedAt != nil || after.AssignedTo != "owner" {
			t.Fatalf("coordinator release=%+v", after)
		}
		if _, err := store.DB().Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`UPDATE tasks SET status='claimed',claimed_by='',claimed_at=NULL WHERE id=?`, task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "release", "task_id": task.ID, "agent_id": taskpolicy.CoordinatorAgentID, "reason": "empty recovery"}); err != nil {
			t.Fatal(err)
		}
		after = b4HandlerGet(t, store, task.ID)
		if after.Status != model.TaskStatusTodo || after.ClaimedBy != "" || after.ClaimedAt != nil || after.AssignedTo != "owner" {
			t.Fatalf("empty release=%+v", after)
		}
	})
	t.Run("release_and_complete", func(t *testing.T) {
		s := b4HandlerStore(t)
		p := b4HandlerPlugin(t, s)
		task := b4HandlerTask(t, s, model.TaskStatusTodo)
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"}); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"release", "complete"} {
			before := b4HandlerGet(t, s, task.ID)
			if _, err := b4HandlerCall(t, p, map[string]any{"action": action, "task_id": task.ID, "agent_id": "intruder", "summary": "summary"}); err == nil {
				t.Fatalf("%s admitted foreign owner", action)
			}
			b4HandlerUnchanged(t, before, b4HandlerGet(t, s, task.ID))
		}
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "release", "task_id": task.ID, "agent_id": "owner", "reason": "handoff"}); err != nil {
			t.Fatal(err)
		}
		released := b4HandlerGet(t, s, task.ID)
		if released.Status != model.TaskStatusTodo || released.ClaimedBy != "" || released.ClaimedAt != nil || released.AssignedTo != "owner" {
			t.Fatalf("release=%+v", released)
		}
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"}); err != nil {
			t.Fatal(err)
		}
		enterPluginCheckedWork(t, p, task.ID)
		if _, err := b4HandlerCall(t, p, map[string]any{"action": "complete", "task_id": task.ID, "agent_id": "owner", "summary": "exact summary"}); err != nil {
			t.Fatal(err)
		}
		after := b4HandlerGet(t, s, task.ID)
		if after.Status != model.TaskStatusCompleted || after.AssignedTo != "owner" || after.ClaimedBy != "" || after.ClaimedAt != nil || after.CompletedAt == nil {
			t.Fatalf("complete=%+v", after)
		}
	})
}

type b4ImportRaceState struct {
	injected bool
	winner   *model.Task
}
type b4ImportTxRace struct {
	storage.Store
	storage.InterchangeImportStore
	state *b4ImportRaceState
}

func (s *b4ImportTxRace) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error {
		return fn(&b4ImportTxRace{Store: tx, InterchangeImportStore: tx.(storage.InterchangeImportStore), state: s.state})
	})
}

// A historical import no longer has a follow-up CAS to race. Inject the
// conflict at its storage boundary after observing a write to the inserted row.
func (s *b4ImportTxRace) CreateHistoricalTask(ctx context.Context, task model.CreateTask, completedAt time.Time) (*model.Task, error) {
	row, err := s.Store.(storage.HistoricalTaskStore).CreateHistoricalTask(ctx, task, completedAt)
	if err != nil {
		return nil, err
	}
	s.state.injected = true
	marker := "transactional import winner"
	s.state.winner, err = s.UpdateTask(ctx, row.ID, model.UpdateTaskData{Description: &marker, ExpectedUpdatedAt: &row.UpdatedAt})
	if err != nil {
		return nil, err
	}
	return nil, model.ErrConflict
}

func TestB4Characterization_InterchangeTaskLifecycle(t *testing.T) {
	historical := time.Date(2025, 1, 2, 3, 4, 5, 123456789, time.UTC)
	for _, tc := range []struct {
		name, status, assigned string
		completed              *time.Time
	}{
		{"todo", "todo", "", nil}, {"claim_owner", "claimed", " owner ", nil}, {"claim_system", "claimed", "", nil}, {"in_progress", "in_progress", "owner", nil}, {"needs_design", "needs_design", "", nil}, {"completed_history", "completed", "owner", &historical}, {"completed_missing", "completed", "", nil}, {"completed_null", "completed", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			env := syncinterchange.NewEnvelope()
			env.Projects = append(env.Projects, syncinterchange.Project{SourceID: "project", Name: "B4 import"})
			env.Tasks = append(env.Tasks, syncinterchange.Task{SourceID: "task", ProjectSourceID: "project", Title: "imported", Status: tc.status, AssignedTo: tc.assigned, CompletedAt: tc.completed})
			path := writeImportEnvelopeFileForTxnTest(t, env)
			if tc.name == "completed_null" {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				if err := json.Unmarshal(raw, &document); err != nil {
					t.Fatal(err)
				}
				document["tasks"].([]any)[0].(map[string]any)["completed_at"] = nil
				raw, err = json.Marshal(document)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := p.handleImportInterchange(context.Background(), importInterchangeParams{File: path})
			if err != nil {
				t.Fatal(err)
			}
			mapped := unmarshalImportTxnResult(t, res)
			id := mapped.SourceToTarget["task"]
			after := b4HandlerGet(t, s, id)
			if string(after.Status) != tc.status || after.JourneyID != "" || after.EpicID != "" {
				t.Fatalf("import=%+v", after)
			}
			if tc.status == "claimed" || tc.status == "in_progress" {
				owner := strings.TrimSpace(tc.assigned)
				if owner == "" {
					owner = model.SystemAgentID
				}
				if after.ClaimedBy != owner || after.AssignedTo != owner || after.ClaimedAt == nil {
					t.Fatalf("owner=%+v", after)
				}
			}
			if tc.status == "completed" {
				if after.CompletedAt == nil || after.ClaimedBy != "" || after.ClaimedAt != nil {
					t.Fatalf("completion=%+v", after)
				}
				if tc.completed != nil && !after.CompletedAt.Equal(*tc.completed) {
					t.Fatalf("historical clock=%v", after.CompletedAt)
				}
			}
			history, e := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: id})
			if e != nil || len(history) != 0 {
				t.Fatalf("import invented audit: %+v %v", history, e)
			}
		})
	}
	t.Run("intervening_import_write", func(t *testing.T) {
		s := b4HandlerStore(t)
		state := &b4ImportRaceState{}
		p := b4HandlerPlugin(t, s)
		env := syncinterchange.NewEnvelope()
		env.Projects = append(env.Projects, syncinterchange.Project{SourceID: "project", Name: "B4 barrier"})
		env.Tasks = append(env.Tasks, syncinterchange.Task{SourceID: "task", ProjectSourceID: "project", Title: "imported", Status: "blocked"})
		ctx := t.Context()
		if err := s.WithTx(ctx, func(tx storage.Store) error {
			wrap := &b4ImportTxRace{Store: tx, state: state}
			_, _, kind, err := p.importInterchangeEnvelope(ctx, wrap, buildServices(wrap, p.projectRoot, false), nil, env)
			if !errors.Is(err, model.ErrConflict) || kind != "task" || state.winner == nil {
				t.Fatalf("kind=%s err=%v", kind, err)
			}
			// Observe the storage winner without the import handler's rollback.
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		b4HandlerUnchanged(t, state.winner, b4HandlerGet(t, s, state.winner.ID))
	})
	t.Run("registered_import_conflict_rolls_back", func(t *testing.T) {
		store := b4HandlerStore(t)
		state := &b4ImportRaceState{}
		wrapped := &b4ImportTxRace{Store: store, InterchangeImportStore: store, state: state}
		p := b4HandlerPlugin(t, wrapped)
		env := syncinterchange.NewEnvelope()
		env.Projects = append(env.Projects, syncinterchange.Project{SourceID: "project", Name: "transactional barrier"})
		env.Tasks = append(env.Tasks, syncinterchange.Task{SourceID: "task", ProjectSourceID: "project", Title: "imported", Status: "blocked"})
		path := writeImportEnvelopeFileForTxnTest(t, env)
		_, err := p.HandleRequest(context.Background(), "import", mustMarshal(t, map[string]any{"action": "import", "file": path}))
		if err == nil || !state.injected || state.winner == nil {
			t.Fatalf("import barrier: err=%v injected=%v", err, state.injected)
		}
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "CONFLICT" || pe.Details["rolled_back"] != true {
			t.Fatalf("rollback error=%v", err)
		}
		for _, table := range []string{"projects", "tasks", "task_status_log"} {
			var n int
			if err := store.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Fatalf("%s retained %d import rows", table, n)
			}
		}
		digest, err := interchangeEnvelopeDigest(env)
		if err != nil {
			t.Fatal(err)
		}
		ledger, err := store.GetInterchangeImport(context.Background(), digest)
		if err != nil || ledger != nil {
			t.Fatalf("rollback ledger=%+v err=%v", ledger, err)
		}
	})

}
