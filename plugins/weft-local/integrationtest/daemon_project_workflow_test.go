package integrationtest

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	pluginmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestHandleEnqueue_UsesProjectWorkflowForTaskDispatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	// Keep project workflow selection independent of the temporary stock artifact
	// pool refusal (KB dad785d8); that refusal has its own admission regression.
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	tmpDir := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	hostStore := store

	project, err := hostStore.CreateProject(context.Background(), pluginmodel.CreateProject{
		Name:        "project-with-process",
		ProcessName: "simple-pipeline",
	})
	if err != nil {
		t.Fatalf("creating project: %v", err)
	}
	task, err := store.CreateTask(context.Background(), pluginmodel.CreateTask{
		ProjectID: project.ID,
		Title:     "Task with project workflow",
	})
	if err != nil {
		t.Fatalf("creating task: %v", err)
	}

	taskService := pluginservice.NewTaskService(pluginservice.DepsFromFullStore(hostStore), pluginservice.WithProjectStore(hostStore))

	enqueuer := &mockEnqueuer{}
	dispatchDeps := mcp.DispatchDeps{
		Lifecycle: newTestDispatchLifecycle(taskService),
		Hydrator:  &mockHydrator{},
	}
	makeTool := func() *mcp.DaemonTool {
		return newReceiptFixtureTool(t, reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
			LocalEnqueuer:   enqueuer,
			DispatchDeps:    &dispatchDeps,
			ProcessResolver: newTestProcessResolver(t),
			// Existing-task dispatch fails closed without a wired prerequisite
			// policy; this test asserts project-workflow resolution, not
			// prerequisite blocking, so wire an allow-all policy (production local
			// wiring always supplies one).
			PrerequisitePolicy: func(_ context.Context, _ mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
				return mcp.PrerequisiteResult{MayBegin: true}, nil
			},
		})
	}
	tool := makeTool()

	t.Run("auto_applies_project_process_when_workflow_omitted", func(t *testing.T) {
		result := callDaemonTool(t, tool, map[string]any{
			"action":  "enqueue",
			"task_id": task.ID,
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected workflow resolved from task project")
		}
		if enqueuer.lastReq.Workflow.ProcessName != "simple-pipeline" {
			t.Errorf("ProcessName = %q, want %q", enqueuer.lastReq.Workflow.ProcessName, "simple-pipeline")
		}

		var parsed struct {
			Workflow string `json:"workflow"`
			Hint     string `json:"hint"`
		}
		if err := json.Unmarshal([]byte(daemonResultText(t, result)), &parsed); err != nil {
			t.Fatalf("parse response: %v", err)
		}
		if parsed.Workflow != "simple-pipeline" {
			t.Errorf("workflow = %q, want %q", parsed.Workflow, "simple-pipeline")
		}
		if parsed.Hint != "" {
			t.Errorf("hint = %q, want empty", parsed.Hint)
		}
	})

	t.Run("force_applies_project_process", func(t *testing.T) {
		tool := makeTool()
		enqueuer.lastReq = mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission()}
		result := callDaemonTool(t, tool, map[string]any{
			"action":  "enqueue",
			"task_id": task.ID,
			"force":   true,
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}
		if wf := enqueuer.lastReq.Workflow; wf == nil || wf.ProcessName != "simple-pipeline" {
			t.Fatalf("forced dispatch lost project workflow: %+v", wf)
		}
	})

	t.Run("project_process_still_applies_when_daemon_default_is_set", func(t *testing.T) {
		enqueuer.lastReq = mcp.EnqueueRequest{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission()}
		toolWithDefault := newReceiptFixtureTool(t, reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
			LocalEnqueuer:   enqueuer,
			DispatchDeps:    &dispatchDeps,
			ProcessResolver: newTestProcessResolver(t),
			DefaultWorkflow: "software-engineering",
			// Existing-task dispatch fails closed without a wired prerequisite
			// policy; allow-all keeps this subtest focused on workflow resolution.
			PrerequisitePolicy: func(_ context.Context, _ mcp.DispatchTask, _ bool) (mcp.PrerequisiteResult, error) {
				return mcp.PrerequisiteResult{MayBegin: true}, nil
			},
		})

		result := callDaemonTool(t, toolWithDefault, map[string]any{
			"action":  "enqueue",
			"task_id": task.ID,
		})

		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}
		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected workflow resolved from task project")
		}
		if enqueuer.lastReq.Workflow.ProcessName != "simple-pipeline" {
			t.Errorf("ProcessName = %q, want %q", enqueuer.lastReq.Workflow.ProcessName, "simple-pipeline")
		}
	})
}
