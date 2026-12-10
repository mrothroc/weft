package mcp_test

import (
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// TestHandleEnqueue_WorkflowStartStateFromPlugin proves the ENQUEUE PATH (not
// merely the resolveWorkflowSpec helper) carries the PLUGIN's answer into the
// WorkflowEnqueueSpec.StartState it hands to the queue.
//
// ⚠️ WHAT THIS TEST USED TO ASSERT, AND WHY THAT CHANGED. Its previous name was
// TestHandleEnqueue_WorkflowStartStateFromTaskStatus, and its subtest
// "task_status_starts_workflow_at_that_status" asserted that the host copied
// task.Status onto the lease whenever the status named a state in the
// definition. That was ADR 0014's accepted cost. ADR 0015 removes it: the host
// no longer matches a status against def.States at all, so the old assertion
// went red on the fix — the correct outcome, not a regression to weaken the fix
// around. The user-visible guarantee survives unchanged in substance (a task
// whose status corresponds to a non-initial work state still dispatches there);
// it is now the plugin, not the host, that says so.
func TestHandleEnqueue_WorkflowStartStateFromPlugin(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{
		{Name: "test-exec", Adapter: "test", MaxConcurrent: 1},
	})

	// The widget-delivery fixture's draft-stage state ("needs_draft") is a
	// non-initial WORK state, as opposed to the process initial ("todo").
	t.Run("plugin_answer_starts_workflow_at_that_state", func(t *testing.T) {
		enqueuer := &mockEnqueuer{}
		fake := &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{
			StartState:  "needs_draft",
			Source:      daemonproto.WorkflowStartSourceStatusMatch,
			ProcessName: "widget-delivery",
		}}
		dispatchDeps := mcp.DispatchDeps{
			Hydrator:  &mockHydrator{},
			Lifecycle: &mockLifecycle{status: "needs_draft"},
		}
		tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
			Enqueuer:                   enqueuer,
			LocalEnqueuer:              enqueuer,
			DispatchDeps:               &dispatchDeps,
			ProcessResolver:            newTestProcessResolver(t),
			PrerequisitePolicy:         allowPrerequisitePolicy,
			WorkflowStartStateResolver: fake,
		})

		result := callDaemonTool(t, tool, map[string]any{
			"executor": "test-exec",
			"action":   "enqueue",
			"task_id":  "task-status-1",
			"workflow": "widget-delivery",
		})
		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected Workflow in enqueue request, got nil")
		}
		wf := enqueuer.lastReq.Workflow
		if wf.StartState != "needs_draft" {
			t.Errorf("StartState = %q, want %q (the plugin's answer); dispatch restarted the workflow at the process initial state instead", wf.StartState, "needs_draft")
		}
		if fake.calls != 1 {
			t.Errorf("resolver calls = %d, want 1: the host must ASK, not infer", fake.calls)
		}
	})

	t.Run("no_resolver_wired_uses_process_initial_and_does_not_match_status", func(t *testing.T) {
		// ADR 0015 § "No daemon owner": a host that cannot ask does not fall
		// back to matching the status. The status here NAMES a real state in
		// widget-delivery, so a lease carrying it would mean the deleted
		// inference is still live.
		enqueuer := &mockEnqueuer{}
		dispatchDeps := mcp.DispatchDeps{
			Hydrator:  &mockHydrator{},
			Lifecycle: &mockLifecycle{status: "needs_draft"},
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
			"task_id":  "task-status-2",
			"workflow": "widget-delivery",
		})
		if result.IsError {
			t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
		}

		if enqueuer.lastReq.Workflow == nil {
			t.Fatal("expected Workflow in enqueue request, got nil")
		}
		wf := enqueuer.lastReq.Workflow
		if wf.StartState == "needs_draft" {
			t.Fatal(`StartState = "needs_draft" with NO resolver wired: the host matched the task status itself, which ADR 0015 deleted`)
		}
		if wf.StartState != "todo" {
			t.Errorf("StartState = %q, want the process initial %q", wf.StartState, "todo")
		}
	})
}
