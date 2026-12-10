package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// testExec satisfies the executor.Executor interface for testing.
type testExec struct{}

func (e *testExec) Execute(ctx context.Context, _ string, quest *executor.Quest) (<-chan executor.Event, error) {
	ch := make(chan executor.Event)
	close(ch)
	return ch, nil
}

// newTestRegistry creates an executor registry with the given configs for testing.
func newTestRegistry(t *testing.T, configs []executor.ExecutorConfig) *executor.ExecutorRegistry {
	t.Helper()
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("test", func(cfg executor.ExecutorConfig) (executor.Executor, error) {
		return &testExec{}, nil
	})
	if err := reg.LoadFromConfig(configs); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	return reg
}

// callDaemonTool is a helper to invoke Handle on DaemonTool with the given arguments.
func callDaemonTool(t *testing.T, tool mcp.Tool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = args

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

// daemonResultText extracts the text content from a CallToolResult.
func daemonResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].(gomcp.TextContent).Text
}

func TestScaleMCPTool(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "worker-a", Adapter: "test", MaxConcurrent: 2},
		{Name: "worker-b", Adapter: "test", MaxConcurrent: 3},
	})
	tool := mcp.NewDaemonTool(reg)

	t.Run("scale_up", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":         "scale",
			"executor":       "worker-a",
			"max_concurrent": float64(5),
		})

		if result.IsError {
			t.Fatalf("scale returned error: %s", daemonResultText(t, result))
		}

		var sr map[string]any
		text := daemonResultText(t, result)
		if err := json.Unmarshal([]byte(text), &sr); err != nil {
			t.Fatalf("unmarshal: %v\ntext: %s", err, text)
		}
		if int(sr["old_max"].(float64)) != 2 {
			t.Errorf("old_max = %v, want 2", sr["old_max"])
		}
		if int(sr["new_max"].(float64)) != 5 {
			t.Errorf("new_max = %v, want 5", sr["new_max"])
		}
		if sr["executor"] != "worker-a" {
			t.Errorf("executor = %q, want %q", sr["executor"], "worker-a")
		}
		if !strings.Contains(sr["message"].(string), "runtime only") {
			t.Errorf("message should mention 'runtime only', got: %s", sr["message"])
		}
	})

	t.Run("scale_missing_executor", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":         "scale",
			"max_concurrent": float64(5),
		})

		if !result.IsError {
			t.Fatal("expected error for missing executor name")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "executor name is required") {
			t.Errorf("error = %q, want mention of executor name", text)
		}
	})

	t.Run("scale_missing_max_concurrent", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":   "scale",
			"executor": "worker-a",
		})

		if !result.IsError {
			t.Fatal("expected error for missing max_concurrent")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "max_concurrent is required") {
			t.Errorf("error = %q, want mention of max_concurrent", text)
		}
	})

	t.Run("scale_nonexistent_executor", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":         "scale",
			"executor":       "nonexistent",
			"max_concurrent": float64(5),
		})

		if !result.IsError {
			t.Fatal("expected error for nonexistent executor")
		}
		text := daemonResultText(t, result)
		// Error is passed through with ref ID — agent needs the detail to act.
		if !strings.Contains(text, "(ref:") {
			t.Errorf("error = %q, want error with ref ID", text)
		}
	})

	t.Run("scale_negative", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":         "scale",
			"executor":       "worker-a",
			"max_concurrent": float64(-1),
		})

		if !result.IsError {
			t.Fatal("expected error for negative max_concurrent")
		}
	})

	t.Run("unknown_action", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action": "restart",
		})

		if !result.IsError {
			t.Fatal("expected error for unknown action")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "unknown action") {
			t.Errorf("error = %q, want 'unknown action'", text)
		}
	})

	t.Run("nil_registry", func(t *testing.T) {
		nilTool := mcp.NewDaemonTool(nil)
		result := callDaemonTool(t, nilTool, map[string]any{
			"action": "profiles",
		})
		if !result.IsError {
			t.Fatal("expected error for nil registry")
		}
	})
}

func TestDaemonTool_Definition(t *testing.T) {
	tool := mcp.NewDaemonTool(nil)
	def := tool.Definition()

	if def.Name != "daemon" {
		t.Fatalf("Definition().Name = %q, want %q", def.Name, "daemon")
	}
	if !strings.Contains(def.Description, "action=enqueue") {
		t.Errorf("description should recommend enqueue, got: %s", def.Description)
	}
	if !strings.Contains(def.Description, "target=remote") || strings.Contains(def.Description, "target=cloud") {
		t.Errorf("description should advertise the remote target, got: %s", def.Description)
	}
	for field, want := range map[string]string{"target": "active queue", "executor": "target=remote", "provider_options": "target=remote"} {
		prop, ok := def.InputSchema.Properties[field].(map[string]any)
		if !ok {
			t.Fatalf("%s property has unexpected shape: %#v", field, def.InputSchema.Properties[field])
		}
		description, _ := prop["description"].(string)
		if !strings.Contains(description, want) || strings.Contains(description, "cloud") {
			t.Errorf("%s description = %q, want %q and neutral wording", field, description, want)
		}
	}
	for _, required := range []string{"action=enqueue placement=adhoc"} {
		if !strings.Contains(def.Description, required) {
			t.Errorf("description missing %q: %s", required, def.Description)
		}
	}
	if !strings.Contains(def.Description, "model") {
		t.Errorf("description should mention model override, got: %s", def.Description)
	}

	actionProp, ok := def.InputSchema.Properties["action"].(map[string]any)
	if !ok {
		t.Fatalf("action property has unexpected shape: %#v", def.InputSchema.Properties["action"])
	}
	var actions []string
	switch enumValues := actionProp["enum"].(type) {
	case []string:
		actions = append(actions, enumValues...)
	case []any:
		actions = make([]string, 0, len(enumValues))
		for _, value := range enumValues {
			action, ok := value.(string)
			if !ok {
				t.Fatalf("action enum entry has unexpected type: %#v", value)
			}
			actions = append(actions, action)
		}
	default:
		t.Fatalf("action enum has unexpected shape: %#v", actionProp["enum"])
	}

	if slices.Contains(actions, "dispatch") {
		t.Fatalf("action enum should not include dispatch: %v", actions)
	}
	if !slices.Contains(actions, "enqueue") {
		t.Fatalf("action enum should include enqueue: %v", actions)
	}
	if !slices.Contains(actions, "redispatch") {
		t.Fatalf("action enum should include redispatch: %v", actions)
	}
	if slices.Contains(actions, "run") {
		t.Errorf("action enum still advertises run: %v", actions)
	}
	// A registered placement name is open-ended, so the schema advertises the
	// built-ins in its description rather than a closed enum.
	placement, ok := def.InputSchema.Properties["placement"].(map[string]any)
	description, _ := placement["description"].(string)
	_, closed := placement["enum"]
	if !ok || closed || placement["default"] != "pool" || !strings.Contains(description, "pool") || !strings.Contains(description, "adhoc") || !strings.Contains(description, "registered placement") {
		t.Errorf("placement must default to pool and describe pool, adhoc and registered names: %v", placement)
	}

	modelProp, ok := def.InputSchema.Properties["model"].(map[string]any)
	if !ok {
		t.Fatalf("model property has unexpected shape: %#v", def.InputSchema.Properties["model"])
	}
	modelDesc, _ := modelProp["description"].(string)
	if !strings.Contains(modelDesc, "default model") {
		t.Fatalf("model description should mention default model, got: %s", modelDesc)
	}
	if !strings.Contains(modelDesc, "action=models") {
		t.Fatalf("model description should mention action=models, got: %s", modelDesc)
	}

	targetProp, ok := def.InputSchema.Properties["target"].(map[string]any)
	if !ok {
		t.Fatalf("target property has unexpected shape: %#v", def.InputSchema.Properties["target"])
	}
	targetDesc, _ := targetProp["description"].(string)
	if !strings.Contains(targetDesc, "action=enqueue") {
		t.Fatalf("target description should mention action=enqueue, got: %s", targetDesc)
	}
	if !strings.Contains(targetDesc, "remote provider execution") {
		t.Fatalf("target description should describe remote provider execution, got: %s", targetDesc)
	}

	// OSS core-neutrality R2: the host no longer exposes provider-shaped
	// completion vocabulary on the enqueue schema. patch_policy and
	// completion_contract were removed; provider tuning is forwarded opaquely
	// via the neutral provider_options param.
	if _, present := def.InputSchema.Properties["patch_policy"]; present {
		t.Errorf("patch_policy must NOT be declared on the schema (provider vocabulary removed from host enqueue)")
	}
	if _, present := def.InputSchema.Properties["completion_contract"]; present {
		t.Errorf("completion_contract must NOT be declared on the schema (provider vocabulary removed from host enqueue)")
	}

	providerOptionsProp, ok := def.InputSchema.Properties["provider_options"].(map[string]any)
	if !ok {
		t.Fatalf("provider_options property missing from input schema: %#v", def.InputSchema.Properties["provider_options"])
	}
	providerOptionsDesc, _ := providerOptionsProp["description"].(string)
	if !strings.Contains(providerOptionsDesc, "provider") {
		t.Errorf("provider_options description should describe opaque provider forwarding, got: %s", providerOptionsDesc)
	}
}

func TestDaemonTool_DispatchActionRemoved(t *testing.T) {
	t.Run("with_registry", func(t *testing.T) {
		reg := newTestRegistry(t, []executor.ExecutorConfig{
			{Name: "worker-a", Adapter: "test", MaxConcurrent: 2},
		})
		tool := mcp.NewDaemonTool(reg)

		result := callDaemonTool(t, tool, map[string]any{
			"action": "dispatch",
		})

		if !result.IsError {
			t.Fatal("expected error for removed dispatch action")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, `unknown action: "dispatch"`) {
			t.Errorf("error = %q, want unknown action for dispatch", text)
		}
	})

	t.Run("without_registry", func(t *testing.T) {
		tool := mcp.NewDaemonTool(nil)

		result := callDaemonTool(t, tool, map[string]any{
			"action": "dispatch",
		})

		if !result.IsError {
			t.Fatal("expected error for removed dispatch action")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, `unknown action: "dispatch"`) {
			t.Errorf("error = %q, want unknown action for dispatch", text)
		}
	})
}

func TestDaemonStatus(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "fast", Adapter: "test", Model: "gpt-4", CostTier: "high", MaxConcurrent: 3},
		{Name: "cheap", Adapter: "test", Model: "mini", CostTier: "low", MaxConcurrent: 5},
	})

	// Acquire some slots to show active sessions.
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot: %v", err)
	}
	if err := reg.AcquireSlot("fast"); err != nil {
		t.Fatalf("AcquireSlot: %v", err)
	}
	if err := reg.AcquireSlot("cheap"); err != nil {
		t.Fatalf("AcquireSlot: %v", err)
	}

	tool := mcp.NewWorkerToolWithDeps(reg, mcp.DaemonToolDeps{}, nil)
	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "registry"})

	if result.IsError {
		t.Fatalf("status returned error: %s", daemonResultText(t, result))
	}

	text := daemonResultText(t, result)
	var status struct {
		Executors  []map[string]any `json:"executors"`
		AtCapacity bool             `json:"at_capacity"`
		Total      int              `json:"total_executors"`
	}
	if err := json.Unmarshal([]byte(text), &status); err != nil {
		t.Fatalf("unmarshal: %v\ntext: %s", err, text)
	}

	if status.Total != 2 {
		t.Errorf("total = %d, want 2", status.Total)
	}
	if status.AtCapacity {
		t.Error("should not be at capacity with slots available")
	}

	// Verify executor details.
	found := map[string]bool{}
	for _, exec := range status.Executors {
		name := exec["name"].(string)
		found[name] = true

		switch name {
		case "fast":
			if int(exec["active_sessions"].(float64)) != 2 {
				t.Errorf("fast active_sessions = %v, want 2", exec["active_sessions"])
			}
			if int(exec["max_concurrent"].(float64)) != 3 {
				t.Errorf("fast max_concurrent = %v, want 3", exec["max_concurrent"])
			}
			if int(exec["available"].(float64)) != 1 {
				t.Errorf("fast available = %v, want 1", exec["available"])
			}
		case "cheap":
			if int(exec["active_sessions"].(float64)) != 1 {
				t.Errorf("cheap active_sessions = %v, want 1", exec["active_sessions"])
			}
		}
	}

	if !found["fast"] || !found["cheap"] {
		t.Error("missing expected executors in status")
	}
}

func TestDaemonToolDefinition(t *testing.T) {
	tool := mcp.NewDaemonTool(nil)
	def := tool.Definition()
	if def.Name != "daemon" {
		t.Errorf("Definition().Name = %q, want %q", def.Name, "daemon")
	}
}

func TestHandleProfiles(t *testing.T) {
	profile := &executor.ExecutorProfile{
		Provider:      "test-provider",
		CostTier:      "low",
		ContextWindow: 128000,
		Strengths:     []string{"debugging", "exploration"},
		Description:   "Test executor for debugging tasks",
	}

	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 2, Profile: profile},
	})

	tool := mcp.NewDaemonTool(reg)
	result := callDaemonTool(t, tool, map[string]any{"action": "profiles"})

	text := daemonResultText(t, result)
	var parsed struct {
		Executors []struct {
			Name          string   `json:"name"`
			Available     bool     `json:"available"`
			Provider      string   `json:"provider"`
			CostTier      string   `json:"cost_tier"`
			ContextWindow int      `json:"context_window"`
			Strengths     []string `json:"strengths"`
			Description   string   `json:"description"`
		} `json:"executors"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("failed to parse profiles response: %v", err)
	}

	if len(parsed.Executors) != 1 {
		t.Fatalf("expected 1 executor, got %d", len(parsed.Executors))
	}

	e := parsed.Executors[0]
	if e.Name != "test-exec" {
		t.Errorf("Name = %q, want %q", e.Name, "test-exec")
	}
	if !e.Available {
		t.Error("expected Available = true")
	}
	if e.Provider != "test-provider" {
		t.Errorf("Provider = %q, want %q", e.Provider, "test-provider")
	}
	if e.CostTier != "low" {
		t.Errorf("CostTier = %q, want %q", e.CostTier, "low")
	}
	if e.ContextWindow != 128000 {
		t.Errorf("ContextWindow = %d, want %d", e.ContextWindow, 128000)
	}
	if len(e.Strengths) != 2 || e.Strengths[0] != "debugging" {
		t.Errorf("Strengths = %v, want [debugging exploration]", e.Strengths)
	}
	if e.Description != "Test executor for debugging tasks" {
		t.Errorf("Description = %q, want %q", e.Description, "Test executor for debugging tasks")
	}
}

type modelListerStub struct {
	models []mcp.AvailableModel
	err    error
}

func (m *modelListerStub) ListModels(context.Context) ([]mcp.AvailableModel, error) {
	return m.models, m.err
}

func TestHandleModels(t *testing.T) {
	tool := mcp.NewDaemonToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		ModelLister: &modelListerStub{
			models: []mcp.AvailableModel{
				{Name: "gpt-5-mini", ContextWindow: 400000, CostTier: "medium"},
				{Name: "gpt-5.4-pro", ContextWindow: 400000, CostTier: "high"},
			},
		},
	})

	result := callDaemonTool(t, tool, map[string]any{"action": "models"})
	if result.IsError {
		t.Fatalf("models returned error: %s", daemonResultText(t, result))
	}

	var parsed struct {
		Models []struct {
			Name          string `json:"name"`
			ContextWindow int    `json:"context_window"`
			CostTier      string `json:"cost_tier"`
		} `json:"models"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("failed to parse models response: %v", err)
	}

	if parsed.Count != 2 {
		t.Fatalf("count = %d, want 2", parsed.Count)
	}
	if len(parsed.Models) != 2 {
		t.Fatalf("len(models) = %d, want 2", len(parsed.Models))
	}
	if parsed.Models[0].Name != "gpt-5-mini" {
		t.Errorf("first model name = %q, want %q", parsed.Models[0].Name, "gpt-5-mini")
	}
	if parsed.Models[0].ContextWindow != 400000 {
		t.Errorf("first context_window = %d, want 400000", parsed.Models[0].ContextWindow)
	}
	if parsed.Models[0].CostTier != "medium" {
		t.Errorf("first cost_tier = %q, want %q", parsed.Models[0].CostTier, "medium")
	}
	if parsed.Models[1].CostTier != "high" {
		t.Errorf("second cost_tier = %q, want %q", parsed.Models[1].CostTier, "high")
	}
}

func TestHandleWorkers_LocalEnginesWithoutCloud(t *testing.T) {
	// A daemon.yaml declaring two executors and zero running worker processes:
	// the response must report zero workers (no synthetic "idle" rows) and list
	// the configured executors separately, in config order.
	root := writeDaemonYAML(t, "max_concurrent: 1\nexecutors:\n  - name: claude\n    adapter: claude\n    max_concurrent: 1\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\n")
	lister := mcp.NewLocalWorkerListerWithSources(
		root,
		func() ([]runtimeregistry.Entry, error) { return nil, nil },
		nil,
	)
	tool := mcp.NewWorkerToolWithDeps(nil, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(), WorkerLister: lister}, nil)

	result := callDaemonTool(t, tool, map[string]any{"action": "list", "view": "execution"})
	if result.IsError {
		t.Fatalf("workers returned error: %s", daemonResultText(t, result))
	}

	var parsed struct {
		Workers             []mcp.WorkerInfo `json:"workers"`
		Count               int              `json:"count"`
		LiveCount           int              `json:"live_count"`
		ConfiguredExecutors []struct {
			Name    string `json:"name"`
			Adapter string `json:"adapter"`
		} `json:"configured_executors"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("failed to parse workers response: %v", err)
	}

	if parsed.Count != 0 || len(parsed.Workers) != 0 {
		t.Fatalf("count = %d, workers = %+v; want zero (no synthetic idle workers)", parsed.Count, parsed.Workers)
	}
	if parsed.LiveCount != 0 {
		t.Fatalf("live_count = %d, want 0", parsed.LiveCount)
	}
	if len(parsed.ConfiguredExecutors) != 2 ||
		parsed.ConfiguredExecutors[0].Name != "claude" ||
		parsed.ConfiguredExecutors[1].Name != "codex" {
		t.Fatalf("configured_executors = %+v, want config order [claude codex]", parsed.ConfiguredExecutors)
	}
	if parsed.ConfiguredExecutors[0].Adapter != "claude" {
		t.Errorf("configured_executors[0].adapter = %q, want claude", parsed.ConfiguredExecutors[0].Adapter)
	}
	if parsed.ConfiguredExecutors[1].Adapter != "codex" {
		t.Errorf("configured_executors[1].adapter = %q, want codex", parsed.ConfiguredExecutors[1].Adapter)
	}
}

// mockHydrator returns a minimal Quest for testing.
type mockHydrator struct {
	title       string
	description string
}

func (m *mockHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	title := m.title
	if title == "" {
		title = "Test task"
	}
	return &executor.Quest{
		Task: executor.TaskIdentity{
			ID:          taskID,
			Title:       title,
			Description: m.description,
		},
	}, nil
}

// mockEnqueuer records SubmitTask calls for testing.
type mockEnqueuer struct {
	guardedExternalFixture
	lastReq mcp.EnqueueRequest
	err     error
}

func (m *mockEnqueuer) SubmitTask(_ context.Context, req mcp.EnqueueRequest) error {
	m.lastReq = req
	return m.err
}

func allowPrerequisitePolicy(_ context.Context, _ mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
	return mcp.PrerequisiteResult{MayBegin: true}, nil
}

// mockLifecycle is a neutral DispatchLifecycle stub for enqueue tests. It
// returns a minimal task for prerequisite checks and exercises
// ProjectProcessNameForTask for the auto-workflow resolution path.
type mockLifecycle struct {
	processName string
	// status is returned as the DispatchTask.Status field from Get. Empty
	// (the zero value) preserves every existing caller's behavior.
	status string
}

func (m *mockLifecycle) Get(_ context.Context, taskID string) (*mcp.DispatchTask, error) {
	return &mcp.DispatchTask{ID: taskID, Status: m.status}, nil
}

func (m *mockLifecycle) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return m.processName, nil
}

func (m *mockLifecycle) ReopenForRedispatch(_ context.Context, _, _, _ string) error { return nil }

func (m *mockLifecycle) RestoreEscalated(_ context.Context, _, _ string) error { return nil }

func (m *mockLifecycle) EscalatedState() string { return "" }

// recordingLifecycle extends mockLifecycle by recording that
// ProjectProcessNameForTask was invoked and with which task id. It provides the
// explicit "the ACTIVE daemon provider method was invoked" evidence the dispatch
// routing fix requires: when the dispatch lifecycle is wired, task-id enqueue
// must resolve the workflow through the provider (task_project_process_name over
// the daemon protocol), not fall through to the global default.
type recordingLifecycle struct {
	mockLifecycle
	invoked         bool
	invokedTaskID   string
	invocationCount int
}

func (r *recordingLifecycle) ProjectProcessNameForTask(_ context.Context, taskID string) (string, error) {
	r.invoked = true
	r.invokedTaskID = taskID
	r.invocationCount++
	return r.processName, nil
}

func TestHandleEnqueue(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	// Set up mock hydrator and enqueuer.
	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "test-task-123",
		"workflow": "simple-pipeline",
		"executor": "claude",
	})

	text := daemonResultText(t, result)
	var parsed struct {
		TaskID string `json:"task_id"`
		Status string `json:"status"`
		Queue  string `json:"queue"`
	}
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		t.Fatalf("failed to parse enqueue response: %v", err)
	}

	if parsed.TaskID != "test-task-123" {
		t.Errorf("TaskID = %q, want %q", parsed.TaskID, "test-task-123")
	}
	if parsed.Status != "enqueued" {
		t.Errorf("Status = %q, want %q", parsed.Status, "enqueued")
	}
	if parsed.Queue != "remote" {
		t.Errorf("Queue = %q, want %q", parsed.Queue, "remote")
	}

	// Verify the enqueuer received the request.
	if enqueuer.lastReq.TaskID != "test-task-123" {
		t.Errorf("enqueuer.TaskID = %q, want %q", enqueuer.lastReq.TaskID, "test-task-123")
	}
	if enqueuer.lastReq.RequiredEngine != "claude" {
		t.Errorf("enqueuer.RequiredEngine = %q, want %q", enqueuer.lastReq.RequiredEngine, "claude")
	}
}

func TestHandleEnqueue_HydratesKnowledgeContext(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	var queries []string

	dispatchDeps := mcp.DispatchDeps{
		Hydrator: &mockHydrator{
			title:       "Hydrate KB decisions for task payload",
			description: "Include relevant architectural context from prior enqueue decisions",
		},
		Lifecycle: &mockLifecycle{},
		KnowledgeSearch: func(_ context.Context, query, projectID string, limit int) (*coreknowledge.SearchResult, error) {
			queries = append(queries, query)
			if !strings.Contains(query, "hydrate") {
				return &coreknowledge.SearchResult{Items: nil}, nil
			}
			return &coreknowledge.SearchResult{
				Items: []coreknowledge.SearchItem{
					{
						ID:      "dec-1",
						Title:   "Hydrate relevant KB decisions during enqueue",
						Snippet: "Workers need prior architectural rationale in the task context.",
					},
				},
			}, nil
		},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-kb-1",
		"workflow": "simple-pipeline",
		"executor": "claude",
	})

	if result.IsError {
		t.Fatalf("expected success, got error: %s", daemonResultText(t, result))
	}
	if len(queries) == 0 {
		t.Fatal("expected knowledge search to be called")
	}

	var quest executor.Quest
	if err := json.Unmarshal(enqueuer.lastReq.TaskSpec, &quest); err != nil {
		t.Fatalf("unmarshal task spec: %v", err)
	}
	if len(quest.Context.Knowledge) != 1 {
		t.Fatalf("knowledge count = %d, want 1", len(quest.Context.Knowledge))
	}
	if quest.Context.Knowledge[0].Title != "Hydrate relevant KB decisions during enqueue" {
		t.Errorf("knowledge title = %q", quest.Context.Knowledge[0].Title)
	}
	if quest.Context.Knowledge[0].Summary != "Workers need prior architectural rationale in the task context." {
		t.Errorf("knowledge summary = %q", quest.Context.Knowledge[0].Summary)
	}
}

// newTestProcessResolver creates a ProcessResolver with all builtin processes
// loaded for testing workflow enqueue.
func newTestProcessResolver(t *testing.T) *process.ProcessResolver {
	t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		fixture.DeliveryProcessName: fixture.DeliveryProcessYAML,
		"simple-pipeline":           processfixture.SimplePipelineProcessYAML,
	})
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("failed to create process resolver: %v", err)
	}
	return resolver
}

func TestHandleEnqueue_WithWorkflow(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	t.Run("enqueue_with_delivery_workflow", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-wf-1",
			"workflow": "widget-delivery",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		// Verify response includes workflow name.
		text := daemonResultText(t, result)
		var parsed struct {
			TaskID   string `json:"task_id"`
			Status   string `json:"status"`
			Queue    string `json:"queue"`
			Workflow string `json:"workflow"`
		}
		if err := json.Unmarshal([]byte(text), &parsed); err != nil {
			t.Fatalf("failed to parse response: %v", err)
		}
		if parsed.Workflow != "widget-delivery" {
			t.Errorf("Workflow = %q, want %q", parsed.Workflow, "widget-delivery")
		}

		// Verify the enqueuer received a WorkflowEnqueueSpec.
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected Workflow in enqueue request, got nil")
		}
		wf := enqueuer.lastReq.Workflow
		if wf.ProcessName != "widget-delivery" {
			t.Errorf("ProcessName = %q, want %q", wf.ProcessName, "widget-delivery")
		}
		if wf.StartState != "todo" {
			t.Errorf("StartState = %q, want %q", wf.StartState, "todo")
		}
		if wf.TargetState != "completed" {
			t.Errorf("TargetState = %q, want %q", wf.TargetState, "completed")
		}
		if wf.ProcessYAML == "" {
			t.Error("expected ProcessYAML to be populated with embedded YAML")
		}
		if !strings.Contains(wf.ProcessYAML, "widget-delivery") {
			t.Error("ProcessYAML should contain the widget-delivery process definition")
		}
	})

	t.Run("enqueue_with_simple_pipeline_workflow", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{} // reset
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-pipeline-1",
			"workflow": "simple-pipeline",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected Workflow in request, got nil")
		}
		wf := enqueuer.lastReq.Workflow
		if wf.ProcessName != "simple-pipeline" {
			t.Errorf("ProcessName = %q, want %q", wf.ProcessName, "simple-pipeline")
		}
		// simple-pipeline: initial=pending, first terminal=done
		if wf.StartState != "pending" {
			t.Errorf("StartState = %q, want %q", wf.StartState, "pending")
		}
		if wf.TargetState != "done" {
			t.Errorf("TargetState = %q, want %q", wf.TargetState, "done")
		}
		if wf.ProcessYAML == "" {
			t.Error("expected ProcessYAML to be populated")
		}
		if !strings.Contains(wf.ProcessYAML, "simple-pipeline") {
			t.Error("ProcessYAML should contain the simple-pipeline process definition")
		}
	})

	t.Run("enqueue_with_default_workflow", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{} // reset
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-default-1",
			"workflow": "default",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected Workflow in request, got nil")
		}
		wf := enqueuer.lastReq.Workflow
		if wf.ProcessName != "default" {
			t.Errorf("ProcessName = %q, want %q", wf.ProcessName, "default")
		}
		// default: initial=todo, first terminal=completed
		if wf.StartState != "todo" {
			t.Errorf("StartState = %q, want %q", wf.StartState, "todo")
		}
		if wf.TargetState != "completed" {
			t.Errorf("TargetState = %q, want %q", wf.TargetState, "completed")
		}
	})

	t.Run("enqueue_without_workflow_refuses", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{} // reset
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-no-wf",
		})

		if !result.IsError || !strings.Contains(daemonResultText(t, result), "dispatch_workflow_required") {
			t.Fatalf("expected workflow refusal: %s", daemonResultText(t, result))
		}
		if enqueuer.lastReq.TaskID != "" {
			t.Fatal("workflow-less task was enqueued")
		}
	})

	t.Run("enqueue_with_unknown_workflow_returns_error", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{} // reset
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-custom-wf",
			"workflow": "nonexistent-process",
		})

		// Unknown workflows should fail closed with an error.
		if !result.IsError {
			t.Fatal("expected error for unknown workflow, got success")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "nonexistent-process") {
			t.Errorf("error should mention the unknown process name, got: %s", text)
		}
	})

	t.Run("enqueue_workflow_without_resolver_returns_error", func(t *testing.T) {
		// Create a tool without a process resolver.
		noResolverDispatchDeps := mcp.DispatchDeps{
			Hydrator:  &mockHydrator{},
			Lifecycle: &mockLifecycle{},
		}
		toolNoResolver := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
			Enqueuer:           enqueuer,
			LocalEnqueuer:      enqueuer,
			DispatchDeps:       &noResolverDispatchDeps,
			PrerequisitePolicy: allowPrerequisitePolicy,
		})

		result := callDaemonTool(t, toolNoResolver, map[string]any{
			"action":   "enqueue",
			"task_id":  "task-no-resolver",
			"executor": "test-exec",
			"workflow": "widget-delivery",
		})

		if !result.IsError {
			t.Fatal("expected error when process resolver not configured")
		}
		text := daemonResultText(t, result)
		if !strings.Contains(text, "process resolver") {
			t.Errorf("error should mention process resolver, got: %s", text)
		}
	})
}

func TestHandleEnqueue_TaskDispatchWithoutProjectProcessDoesNotUseDaemonDefault(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	projectRoot := t.TempDir()
	cfg := config.Default()
	cfg.Process = "widget-delivery"
	if err := config.WriteKey(projectRoot, "process", cfg.Process); err != nil {
		t.Fatalf("write process config: %v", err)
	}

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		ProjectRoot:        projectRoot,
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	t.Run("refuses_without_workflow", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-config-default",
		})

		if !result.IsError || !strings.Contains(daemonResultText(t, result), "dispatch_workflow_required") {
			t.Fatalf("expected workflow refusal: %s", daemonResultText(t, result))
		}
		if enqueuer.lastReq.TaskID != "" {
			t.Fatal("workflow-less task was enqueued")
		}
	})

	t.Run("explicit_workflow_overrides_configured_process", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{}
		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-config-override",
			"workflow": "simple-pipeline",
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected explicit workflow to be preserved")
		}
		if enqueuer.lastReq.Workflow.ProcessName != "simple-pipeline" {
			t.Errorf("ProcessName = %q, want %q", enqueuer.lastReq.Workflow.ProcessName, "simple-pipeline")
		}
	})
}

// TestHandleEnqueue_TaskDispatchAutoAppliesProjectProcess covers the headline
// acceptance criterion: enqueuing with a task_id (and no explicit workflow=)
// auto-applies the task's project-configured process so gates run by default.
func TestHandleEnqueue_TaskDispatchAutoAppliesProjectProcess(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{processName: "widget-delivery"},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "task-auto-wf",
	})

	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}

	// The response should report the auto-resolved workflow with no warning hint.
	var parsed struct {
		Workflow string `json:"workflow"`
		Hint     string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if parsed.Workflow != "widget-delivery" {
		t.Errorf("workflow = %q, want %q", parsed.Workflow, "widget-delivery")
	}
	if parsed.Hint != "" {
		t.Errorf("hint = %q, want empty (workflow was auto-applied)", parsed.Hint)
	}

	// The enqueuer must receive the resolved WorkflowEnqueueSpec.
	if enqueuer.lastReq.Workflow == nil {
		t.Fatal("expected auto-applied Workflow in enqueue request, got nil")
	}
	if enqueuer.lastReq.Workflow.ProcessName != "widget-delivery" {
		t.Errorf("ProcessName = %q, want %q", enqueuer.lastReq.Workflow.ProcessName, "widget-delivery")
	}
}

// TestHandleEnqueue_RoutesProcessNameToActiveDaemonProvider proves the dispatch
// routing contract behind defect 2: a task-id enqueue (no explicit workflow,
// force=false) must resolve the workflow by INVOKING the active daemon
// provider's ProjectProcessNameForTask (which the cloud plugin serves via
// task_project_process_name since #836), not by falling through to the global
// default. The recording fake gives direct evidence the method was called with
// the enqueued task id, and the resolved workflow must be the provider's answer.
func TestHandleEnqueue_RoutesProcessNameToActiveDaemonProvider(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	lifecycle := &recordingLifecycle{mockLifecycle: mockLifecycle{processName: "widget-delivery"}}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: lifecycle,
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "task-route-1",
	})
	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}

	// Evidence the ACTIVE daemon provider method was invoked (not the default fallback).
	if !lifecycle.invoked {
		t.Fatal("ProjectProcessNameForTask was not invoked; workflow resolution bypassed the active daemon provider")
	}
	if lifecycle.invokedTaskID != "task-route-1" {
		t.Errorf("ProjectProcessNameForTask invoked with task id %q, want %q", lifecycle.invokedTaskID, "task-route-1")
	}

	// The resolved workflow must be the provider's answer, carried onto the wire.
	var parsed struct {
		Workflow string `json:"workflow"`
		Hint     string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if parsed.Workflow != "widget-delivery" {
		t.Errorf("resolved workflow = %q, want %q (from the active daemon provider)", parsed.Workflow, "widget-delivery")
	}
	if enqueuer.lastReq.Workflow == nil || enqueuer.lastReq.Workflow.ProcessName != "widget-delivery" {
		t.Fatalf("enqueue request workflow = %+v, want ProcessName widget-delivery", enqueuer.lastReq.Workflow)
	}
}

func TestHandleEnqueue_TaskDispatchForceResolvesProjectProcess(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Hydrator:  &mockHydrator{},
		Lifecycle: &mockLifecycle{processName: "widget-delivery"},
	}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		Enqueuer:           enqueuer,
		LocalEnqueuer:      enqueuer,
		DispatchDeps:       &dispatchDeps,
		ProcessResolver:    newTestProcessResolver(t),
		PrerequisitePolicy: allowPrerequisitePolicy,
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor": "test-exec",
		"action":   "enqueue",
		"task_id":  "task-force",
		"force":    true,
	})

	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}

	var parsed struct {
		Workflow string `json:"workflow"`
		Hint     string `json:"hint"`
	}
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if parsed.Workflow != "widget-delivery" || parsed.Hint != "" || enqueuer.lastReq.Workflow == nil {
		t.Fatalf("forced dispatch lost project workflow: %+v", parsed)
	}
}

func TestHandleEnqueue_PromptModeDoesNotAutoApplyWorkflow(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	projectRoot := t.TempDir()
	cfg := config.Default()
	cfg.Process = "widget-delivery"
	if err := config.WriteKey(projectRoot, "process", cfg.Process); err != nil {
		t.Fatalf("write process config: %v", err)
	}

	enqueuer := &mockEnqueuer{}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		Enqueuer:      enqueuer,
		LocalEnqueuer: enqueuer,
		ProjectRoot:   projectRoot,
		TaskCreator:   newTestTaskCreator(),
	})

	result := callDaemonTool(t, tool, map[string]any{
		"executor":   "test-exec",
		"action":     "enqueue",
		"prompt":     "run an adhoc task",
		"project_id": "project-1",
	})

	if result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}
	if enqueuer.lastReq.Workflow != nil {
		t.Fatalf("expected prompt enqueue to omit workflow, got %+v", enqueuer.lastReq.Workflow)
	}

	var parsed map[string]any
	if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if _, exists := parsed["workflow"]; exists {
		t.Errorf("expected no workflow in response, got %v", parsed["workflow"])
	}
}

func TestHandleEnqueue_NoEnqueuer(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	tool := mcp.NewDaemonTool(reg)
	// No enqueuer set.

	result := callDaemonTool(t, tool, map[string]any{
		"action":  "enqueue",
		"task_id": "test-task",
	})

	if !result.IsError {
		t.Fatal("expected error when enqueuer not configured")
	}
}

// fakeStartStateResolver is a WorkflowStartStateResolver stub that RECORDS the
// request it was asked and returns a canned answer or error. Recording the
// request is what makes the cutover tests discriminating: the host must
// FORWARD the opaque status rather than interpret it (ADR 0015).
type fakeStartStateResolver struct {
	answer  mcp.WorkflowStartStateAnswer
	err     error
	calls   int
	lastReq mcp.WorkflowStartStateRequest
}

func (f *fakeStartStateResolver) ResolveWorkflowStartState(_ context.Context, req mcp.WorkflowStartStateRequest) (mcp.WorkflowStartStateAnswer, error) {
	f.calls++
	f.lastReq = req
	return f.answer, f.err
}
