package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

func b5CharacterizationCall(t *testing.T, p *Plugin, id string, fields map[string]any, wire bool) ([]byte, error) {
	t.Helper()
	fields["action"], fields["task_id"] = "update", id
	raw := mustMarshal(t, fields)
	if wire {
		return p.HandleRequest(context.Background(), "tasks", raw)
	}
	var req updateTaskParams
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatal(err)
	}
	res, err := p.handleTaskUpdate(context.Background(), req)
	if err != nil {
		return nil, err
	}
	return res.encode(res.value)
}

func b5CharacterizationHistory(t *testing.T, s *sqlite.SQLiteStore, id string) []model.StatusTransition {
	t.Helper()
	rows, err := s.ListStatusTransitions(context.Background(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func b5CharacterizationFailAudit(t *testing.T, s *sqlite.SQLiteStore) {
	t.Helper()
	if _, err := s.DB().Exec(`CREATE TRIGGER b5_reject_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(FAIL,'B5 characterization audit rejected'); END`); err != nil {
		t.Fatal(err)
	}
}

func b5CharacterizationError(t *testing.T, err error, sentinel error, wire bool, message string) {
	t.Helper()
	// Internal details are deliberately hidden by the wire error mapper.
	if wire && sentinel == nil {
		message = "internal error processing task"
	}
	if err == nil || (message != "" && !strings.Contains(err.Error(), message)) {
		t.Fatalf("want refusal containing %q, got %v", message, err)
	}
	if !wire {
		if sentinel != nil && !errors.Is(err, sentinel) {
			t.Fatalf("want %v, got %v", sentinel, err)
		}
		return
	}
	code := "INTERNAL"
	if errors.Is(sentinel, model.ErrInvalid) {
		code = "INVALID_PARAMS"
	}
	if errors.Is(sentinel, model.ErrForbidden) {
		code = "FORBIDDEN"
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("want wire %s, got %v", code, err)
	}
}

func TestB5Characterization_CombinedRefusal(t *testing.T) {
	cases := []struct {
		name                            string
		from                            model.TaskStatus
		fields                          map[string]any
		sentinel                        error
		message                         string
		evaluator, audit, normalization bool
	}{
		{name: "illegal_edge", from: model.TaskStatusTodo, fields: map[string]any{"status": "completed"}, sentinel: model.ErrInvalid, message: "cannot transition"},
		{name: "forced_invalid_status", from: model.TaskStatusTodo, fields: map[string]any{"status": "nonexistent", "force": true}, sentinel: model.ErrInvalid, message: "invalid status"},
		{name: "forced_missing_claimant", from: model.TaskStatusTodo, fields: map[string]any{"status": "in_progress", "force": true}, sentinel: model.ErrInvalid, message: "requires a claimant"},
		{name: "evaluator_refusal", from: model.TaskStatusTodo, fields: map[string]any{"status": "needs_design"}, sentinel: model.ErrForbidden, evaluator: true},
		{name: "clear_missing_pair", from: model.TaskStatusNeedsDesign, fields: map[string]any{"status": "todo", "design_cleared_by": "operator"}, sentinel: model.ErrInvalid, message: "clear"},
		{name: "clear_wrong_target", from: model.TaskStatusNeedsDesign, fields: map[string]any{"status": "claimed", "design_cleared_by": "operator", "design_cleared_reason": "scope"}, sentinel: model.ErrInvalid, message: "todo"},
		{name: "clear_audit_failure", from: model.TaskStatusNeedsDesign, fields: map[string]any{"status": "todo", "design_cleared_by": "operator", "design_cleared_reason": "scope"}, audit: true, message: "B5 characterization audit rejected"},
		{name: "normalization_refusal", from: model.TaskStatusTodo, fields: map[string]any{"status": "todo", "needs_design": true}, sentinel: model.ErrInvalid, normalization: true, message: "status conflicts"},
	}
	for _, tc := range cases {
		for _, wire := range []bool{false, true} {
			name := tc.name + map[bool]string{false: "/direct", true: "/wire"}[wire]
			t.Run(name, func(t *testing.T) {
				s := b4HandlerStore(t)
				p := b4HandlerPlugin(t, s)
				before := b4HandlerTask(t, s, tc.from)
				if tc.audit {
					b5CharacterizationFailAudit(t, s)
				}
				if tc.evaluator {
					p.services.entity.Tasks = service.NewTaskService(service.DepsFromFullStore(s), b5TestPolicy(func(context.Context, *model.Task, model.TaskStatus, model.TaskStatus) error {
						return model.ErrForbidden
					}))
				}
				fields := map[string]any{"name": "requested title", "description": "requested description"}
				for k, v := range tc.fields {
					fields[k] = v
				}
				_, err := b5CharacterizationCall(t, p, before.ID, fields, wire)
				b5CharacterizationError(t, err, tc.sentinel, wire, tc.message)
				after := b4HandlerGet(t, s, before.ID)
				b4HandlerUnchanged(t, before, after)
				if rows := b5CharacterizationHistory(t, s, before.ID); len(rows) != 0 {
					t.Fatalf("refusal wrote history: %+v", rows)
				}
			})
		}
	}
}

type b5NormalizationCase struct {
	name                                             string
	fields                                           map[string]any
	title, description, criteria, priority, assignee string
	hours                                            float64
	status                                           model.TaskStatus
	invalid                                          bool
}

func b5NormalizationCases() []b5NormalizationCase {
	base := b5NormalizationCase{title: "original", description: "description", criteria: "criteria", priority: "medium", assignee: "durable-owner", hours: 3, status: model.TaskStatusNeedsDesign}
	specs := []b5NormalizationCase{
		{name: "top", fields: map[string]any{"name": "top", "description": "top desc", "status": "needs_design"}, title: "top", description: "top desc"},
		{name: "nested", fields: map[string]any{"update_fields": map[string]any{"name": "nested", "description": "nested desc", "status": "needs_design"}}, title: "nested", description: "nested desc"},
		{name: "mixed_top_wins", fields: map[string]any{"name": "top", "description": "top desc", "status": "needs_design", "update_fields": map[string]any{"name": "nested", "description": "nested desc", "status": "completed", "priority": "high"}}, title: "top", description: "top desc", priority: "high"},
		{name: "null_nested_fill", fields: map[string]any{"name": nil, "description": nil, "status": nil, "update_fields": map[string]any{"name": "nested", "description": "nested desc", "status": "needs_design"}}, title: "nested", description: "nested desc"},
		{name: "omitted_data", fields: map[string]any{"status": "needs_design"}},
		{name: "null_data", fields: map[string]any{"status": "needs_design", "name": nil, "description": nil, "estimated_hours": nil}},
		{name: "empty_zero", fields: map[string]any{"status": "needs_design", "assigned_agent": "", "estimated_hours": 0}},
		{name: "nested_empty_zero", fields: map[string]any{"update_fields": map[string]any{"status": "needs_design", "assigned_agent": "", "estimated_hours": 0}}},
		{name: "needs_design_true", fields: map[string]any{"name": "top", "needs_design": true}, title: "top"},
		{name: "nested_needs_design_true", fields: map[string]any{"update_fields": map[string]any{"name": "nested", "needs_design": true}}, title: "nested"},
		{name: "needs_design_false", fields: map[string]any{"name": "top", "needs_design": false}, title: "top", status: model.TaskStatusTodo},
		{name: "nested_needs_design_false", fields: map[string]any{"update_fields": map[string]any{"name": "nested", "needs_design": false}}, title: "nested", status: model.TaskStatusTodo},
		{name: "matching_status", fields: map[string]any{"name": "top", "needs_design": true, "status": "needs_design"}, title: "top"},
		{name: "conflicting_status", fields: map[string]any{"name": "top", "needs_design": true, "status": "todo"}, invalid: true},
		{name: "nested_conflicting_status", fields: map[string]any{"update_fields": map[string]any{"name": "nested", "needs_design": true, "status": "todo"}}, invalid: true},
		{name: "invalid_priority", fields: map[string]any{"name": "top", "status": "needs_design", "priority": "unknown"}, invalid: true},
		{name: "empty_priority", fields: map[string]any{"name": "top", "status": "needs_design", "priority": ""}, invalid: true},
		{name: "nested_empty_priority", fields: map[string]any{"update_fields": map[string]any{"name": "nested", "status": "needs_design", "priority": ""}}, invalid: true},
	}
	for i := range specs {
		c := &specs[i]
		if c.title == "" {
			c.title = base.title
		}
		if c.description == "" {
			c.description = base.description
		}
		c.criteria = base.criteria
		if c.priority == "" {
			c.priority = base.priority
		}
		c.assignee = base.assignee
		c.hours = base.hours
		if c.status == "" {
			c.status = base.status
		}
		if strings.Contains(c.name, "empty_zero") {
			c.assignee = ""
			c.hours = 0
		}
	}
	return specs
}

func TestB5Characterization_CombinedNormalization(t *testing.T) {
	for _, tc := range b5NormalizationCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			_, err := b5CharacterizationCall(t, p, before.ID, tc.fields, false)
			after := b4HandlerGet(t, s, before.ID)
			if tc.invalid {
				b5CharacterizationError(t, err, model.ErrInvalid, false, "")
				b4HandlerUnchanged(t, before, after)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			expected := *before
			expected.Title = tc.title
			expected.Description = tc.description
			expected.AcceptanceCriteria = tc.criteria
			expected.Priority = tc.priority
			expected.AssignedTo = tc.assignee
			expected.EstimatedHours = tc.hours
			expected.Status = tc.status
			expected.UpdatedAt = after.UpdatedAt
			b4HandlerUnchanged(t, &expected, after)
			if before.UpdatedAt.Equal(after.UpdatedAt) {
				t.Fatal("update did not advance version")
			}
			wantHistory := 0
			if tc.status != before.Status {
				wantHistory = 1
			}
			if rows := b5CharacterizationHistory(t, s, before.ID); len(rows) != wantHistory {
				t.Fatalf("history=%+v want count %d", rows, wantHistory)
			}
		})
	}
}

func TestB5Characterization_CombinedForceAndAudit(t *testing.T) {
	cases := []struct {
		name                             string
		from, to                         model.TaskStatus
		force, audit, statusOnly, refuse bool
		actor, clearActor, clearReason   string
	}{
		{name: "forced", from: model.TaskStatusTodo, to: model.TaskStatusCompleted, force: true, actor: "caller"},
		{name: "force_invalid_status", from: model.TaskStatusTodo, to: "nonexistent", force: true, refuse: true},
		{name: "force_owned_invariant", from: model.TaskStatusTodo, to: model.TaskStatusInProgress, force: true, refuse: true},
		{name: "combined_ordinary_audit_failure", from: model.TaskStatusTodo, to: model.TaskStatusBlocked, force: true, audit: true, refuse: true},
		{name: "status_only_audit_failure", from: model.TaskStatusTodo, to: model.TaskStatusBlocked, force: true, audit: true, statusOnly: true},
		{name: "clear_audit_failure", from: model.TaskStatusNeedsDesign, to: model.TaskStatusTodo, audit: true, refuse: true, clearActor: " operator ", clearReason: " scope "},
		{name: "clear", from: model.TaskStatusNeedsDesign, to: model.TaskStatusTodo, actor: "ignored caller", clearActor: " operator ", clearReason: " scope "},
		{name: "system_actor", from: model.TaskStatusTodo, to: model.TaskStatusNeedsDesign},
		{name: "same_status", from: model.TaskStatusTodo, to: model.TaskStatusTodo, actor: "caller"},
	}
	for _, tc := range cases {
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

			if tc.audit {
				b5CharacterizationFailAudit(t, s)
			}
			historyBefore := b5CharacterizationHistory(t, s, before.ID)
			fields := map[string]any{"status": string(tc.to), "force": tc.force, "agent_id": tc.actor, "reason": "ordinary reason", "design_cleared_by": tc.clearActor, "design_cleared_reason": tc.clearReason}
			if !tc.statusOnly {
				fields["name"] = "requested title"
				fields["description"] = "requested description"
			}
			_, err := b5CharacterizationCall(t, p, before.ID, fields, true)
			if (err != nil) != tc.refuse {
				t.Fatalf("refuse=%v err=%v", tc.refuse, err)
			}
			if tc.audit && tc.refuse {
				b5CharacterizationError(t, err, nil, true, "")
			}
			after := b4HandlerGet(t, s, before.ID)
			expected := *before
			expected.UpdatedAt = after.UpdatedAt
			if !tc.statusOnly && !tc.refuse {
				expected.Title = "requested title"
				expected.Description = "requested description"
			}
			if !tc.refuse {
				expected.Status = tc.to
			}
			if tc.to == model.TaskStatusCompleted && !tc.refuse {
				if after.CompletedAt == nil {
					t.Fatal("completion timestamp absent")
				}
				expected.CompletedAt = after.CompletedAt
				expected.ClaimedBy, expected.ClaimedAt = "", nil
			}
			if tc.refuse {
				b4HandlerUnchanged(t, before, after)
			} else {
				b4HandlerUnchanged(t, &expected, after)
				if before.UpdatedAt.Equal(after.UpdatedAt) {
					t.Fatal("write did not advance version")
				}
			}
			rows := b5CharacterizationHistory(t, s, before.ID)
			if len(rows) < len(historyBefore) || !reflect.DeepEqual(rows[:len(historyBefore)], historyBefore) {
				t.Fatal("update changed prerequisite audit rows")
			}
			rows = rows[len(historyBefore):]
			want := 0
			if !tc.refuse && !tc.audit && tc.to != tc.from {
				want = 1
			}
			if len(rows) != want {
				t.Fatalf("history=%+v want count %d", rows, want)
			}
			if want == 1 {
				actor := tc.actor
				if actor == "" {
					actor = model.SystemAgentID
				}
				reason := "ordinary reason"
				if tc.clearActor != "" {
					actor = strings.TrimSpace(tc.clearActor)
					reason = taskaudit.DesignClearReasonPrefix + strings.TrimSpace(tc.clearReason)
				}
				if rows[0].ChangedBy != actor || rows[0].Reason != reason || rows[0].FromStatus != string(tc.from) || rows[0].ToStatus != string(tc.to) {
					t.Fatalf("audit mapping=%+v", rows[0])
				}
			}
		})
	}
}

func TestB5Characterization_CombinedPolicyData(t *testing.T) {
	s := b4HandlerStore(t)
	p := b4HandlerPlugin(t, s)
	before := b4HandlerTask(t, s, model.TaskStatusTodo)
	release, err := s.CreateRelease(context.Background(), model.CreateRelease{ProjectID: before.ProjectID, Name: "proposed release", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	var observed *model.Task
	checks := 0
	p.services.entity.Tasks = service.NewTaskService(service.DepsFromFullStore(s), b5TestPolicy(func(_ context.Context, task *model.Task, from, to model.TaskStatus) error {
		checks++
		copy := *task
		observed = &copy
		if from != model.TaskStatusTodo || to != model.TaskStatusNeedsDesign {
			t.Errorf("edge=%s -> %s", from, to)
		}
		return model.ErrForbidden
	}))
	_, err = b5CharacterizationCall(t, p, before.ID, map[string]any{"name": "proposed title", "description": "proposed description", "assigned_agent": "proposed assignee", "release_id": release.ID, "status": "needs_design", "release_addition_approved_by": "fixture operator", "release_addition_reason": "exercise combined lifecycle policy"}, false)
	b5CharacterizationError(t, err, model.ErrForbidden, false, "")
	if checks != 1 || observed == nil {
		t.Fatalf("checks=%d observed=%+v", checks, observed)
	}
	expected := *before
	expected.Title = "proposed title"
	expected.Description = "proposed description"
	expected.AssignedTo = "proposed assignee"
	expected.ReleaseID = release.ID
	// The subject's timestamp is incidental; policy must see proposed data and original status.
	subject := *observed
	subject.UpdatedAt = before.UpdatedAt
	b4HandlerUnchanged(t, &expected, &subject)
	after := b4HandlerGet(t, s, before.ID)
	b4HandlerUnchanged(t, before, after)
	if rows := b5CharacterizationHistory(t, s, before.ID); len(rows) != 0 {
		t.Fatalf("refusal history=%+v", rows)
	}
}

const b5CharacterizationTaskGolden = `{"id":"<task>","project_id":"<project>","epic_id":"","journey_id":"","release_id":"<release>","title":"<title>","description":"description","acceptance_criteria":"criteria","status":"<status>","priority":"medium","assigned_to":"durable-owner","claimed_by":"","claimed_at":null,"locked_by":"","estimated_hours":3,"created_at":"<created>","updated_at":"<updated>","completed_at":null}`

func TestB5Characterization_CombinedResponseGolden(t *testing.T) {
	for _, tc := range []struct {
		name, status, title string
		fields              map[string]any
	}{
		{"valid", "needs_design", "new title", map[string]any{"name": "new title", "status": "needs_design"}},
		{"forced", "blocked", "new title", map[string]any{"name": "new title", "status": "blocked", "force": true}},
		{"normalized", "needs_design", "new title", map[string]any{"update_fields": map[string]any{"name": "new title", "needs_design": true}}},
		{"same_status", "todo", "new title", map[string]any{"name": "new title", "status": "todo"}},
		{"data_only", "todo", "new title", map[string]any{"name": "new title"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := b4HandlerStore(t)
			p := b4HandlerPlugin(t, s)
			before := b4HandlerTask(t, s, model.TaskStatusTodo)
			raw, err := b5CharacterizationCall(t, p, before.ID, tc.fields, true)
			if err != nil {
				t.Fatal(err)
			}
			var response model.Task
			if err := json.Unmarshal(raw, &response); err != nil {
				t.Fatal(err)
			}
			if response.ID != before.ID || response.ProjectID != before.ProjectID || response.ReleaseID != before.ReleaseID || !response.CreatedAt.Equal(before.CreatedAt) || response.UpdatedAt.IsZero() || response.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("response identity/timestamps=%+v", response)
			}
			b4HandlerUnchanged(t, b4HandlerGet(t, s, before.ID), &response)
			var got map[string]any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			for k, v := range map[string]string{"id": "<task>", "project_id": "<project>", "release_id": "<release>", "created_at": "<created>", "updated_at": "<updated>"} {
				got[k] = v
			}
			wantText := strings.NewReplacer("<title>", tc.title, "<status>", tc.status).Replace(b5CharacterizationTaskGolden)
			var want map[string]any
			if err := json.Unmarshal([]byte(wantText), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("response golden mismatch\ngot: %s\nwant: %s", mustMarshal(t, got), mustMarshal(t, want))
			}
		})
	}
}
