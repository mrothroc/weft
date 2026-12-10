package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// tasks.batch accepts the update payload under either the advertised
// `update_fields` spelling or the legacy `update` alias. The flat schema
// `required` list marks only `filter`, so the handler owns the one-of rule.
// Presence is plain pointer presence: an explicit null is absent, {} is present
// (and may then be refused by the service for carrying no fields, identically
// for both spellings).
func TestTasksBatchAcceptsLegacyUpdateAlias(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project := createBatchTestProject(t, p, ctx)
	taskID := createBatchTestTask(t, p, ctx, project)

	for _, tc := range []struct {
		name  string
		extra map[string]any
	}{
		{"advertised-update_fields", map[string]any{"update_fields": map[string]any{"priority": "high"}}},
		{"legacy-update", map[string]any{"update": map[string]any{"priority": "high"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}}
			for k, v := range tc.extra {
				args[k] = v
			}
			raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
			if err != nil {
				t.Fatalf("tasks batch %s: %v", tc.name, err)
			}
			var resp struct {
				Updated int `json:"updated"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				t.Fatalf("unmarshal batch: %v", err)
			}
			if resp.Updated != 1 {
				t.Fatalf("batch %s updated = %d, want 1", tc.name, resp.Updated)
			}
			if got := getBatchTestTask(t, p, ctx, taskID); got.Priority != "high" {
				t.Fatalf("batch %s priority = %q, want high", tc.name, got.Priority)
			}
		})
	}
}

// An empty object is PRESENT for the one-of rule, and the two spellings must
// therefore behave IDENTICALLY at every layer: both reach the service, which
// refuses a fieldless update with the same message. Before the pointer change
// update_fields:{} was accepted by the presence rule while update:{} was
// refused by it, an asymmetry this pins away.
func TestTasksBatchEmptyUpdateObjectIsPresenceSymmetric(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project := createBatchTestProject(t, p, ctx)
	createBatchTestTask(t, p, ctx, project)

	messages := make(map[string]string, 2)
	for _, key := range []string{"update_fields", "update"} {
		t.Run(key, func(t *testing.T) {
			raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
				"action": "batch",
				"filter": map[string]any{"project_id": project},
				key:      map[string]any{},
			}))
			if err == nil {
				t.Fatalf("batch %s:{} succeeded: %s", key, raw)
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
				t.Fatalf("batch %s:{}: want INVALID_PARAMS, got %v", key, err)
			}
			if strings.Contains(pe.Message, "missing required field") {
				t.Fatalf("batch %s:{} was refused by the presence rule (%q), not the service", key, pe.Message)
			}
			messages[key] = pe.Message
		})
	}
	if messages["update_fields"] != messages["update"] {
		t.Fatalf("empty-update refusals differ between spellings: update_fields=%q update=%q",
			messages["update_fields"], messages["update"])
	}
}

func TestTasksBatchWithoutUpdateRefuses(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project := createBatchTestProject(t, p, ctx)
	createBatchTestTask(t, p, ctx, project)

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"neither-key", map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}}},
		{"update-null", map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}, "update": nil}},
		{"update_fields-null", map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}, "update_fields": nil}},
		{"both-null", map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}, "update": nil, "update_fields": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, tc.args))
			if err == nil {
				t.Fatalf("batch %s succeeded: %s", tc.name, raw)
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
				t.Fatalf("batch %s: want INVALID_PARAMS, got %v", tc.name, err)
			}
			if !strings.Contains(pe.Message, "update_fields") {
				t.Fatalf("refusal %q does not name update_fields", pe.Message)
			}
		})
	}
}

func createBatchTestProject(t *testing.T, p *Plugin, ctx context.Context) string {
	t.Helper()
	raw, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{"action": "create", "name": "batch-proj"}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	return proj.ID
}

func createBatchTestTask(t *testing.T, p *Plugin, ctx context.Context, projectID string) string {
	t.Helper()
	raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "batch target",
	}))
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	var task struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	return task.ID
}

func getBatchTestTask(t *testing.T, p *Plugin, ctx context.Context, taskID string) struct {
	Priority string `json:"priority"`
} {
	t.Helper()
	raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{"action": "get", "task_id": taskID}))
	if err != nil {
		t.Fatalf("get task: %v", err)
	}
	var task struct {
		Priority string `json:"priority"`
	}
	if err := json.Unmarshal(raw, &task); err != nil {
		t.Fatalf("unmarshal task: %v", err)
	}
	return task
}
