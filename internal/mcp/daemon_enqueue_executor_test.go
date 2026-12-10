package mcp_test

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// TestEnqueueLocalInvalidExplicitExecutorRefusedBeforeDurableEffects pins the
// ordering dispatch owns: an explicit but unregistered engine
// is refused before the ad-hoc prompt path creates its task, begins a session or
// writes a queue row. A registered explicit engine remains unchanged.
func TestEnqueueLocalInvalidExplicitExecutorRefusedBeforeDurableEffects(t *testing.T) {
	t.Run("invalid explicit executor creates nothing", func(t *testing.T) {
		reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
		creator := newTestTaskCreator()
		beginner := &sessionFakeBeginner{}
		tool, localQueue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
			ProjectRoot:         t.TempDir(),
			TaskCreator:         creator,
			WorkSessionBeginner: beginner,
		})

		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     "do something locally",
			"executor":   "missing",
			"project_id": "test-project",
		})

		if !result.IsError {
			t.Fatal("enqueue with an unregistered explicit executor returned success; want a named refusal")
		}
		text := daemonResultText(t, result)
		for _, want := range []string{`unknown local executor "missing"`, "test"} {
			if !strings.Contains(text, want) {
				t.Errorf("error = %q, want it to contain %q", text, want)
			}
		}
		if created := creator.counter.Load(); created != 0 {
			t.Errorf("ad-hoc tasks created = %d, want 0: the executor refusal must precede task creation", created)
		}
		if began := beginner.beginCalls.Load(); began != 0 {
			t.Errorf("work sessions begun = %d, want 0: the executor refusal must precede session creation", began)
		}
		if rows := localQueue.Count(); rows != 0 {
			t.Errorf("queued rows = %d, want 0: the executor refusal must precede queue insertion", rows)
		}
	})

	t.Run("valid explicit executor is unchanged", func(t *testing.T) {
		reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
		creator := newTestTaskCreator()
		beginner := &sessionFakeBeginner{}
		tool, localQueue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
			ProjectRoot:         t.TempDir(),
			TaskCreator:         creator,
			WorkSessionBeginner: beginner,
		})

		result := callDaemonTool(t, tool, map[string]any{
			"action":     "enqueue",
			"prompt":     "do something locally",
			"executor":   "test",
			"project_id": "test-project",
		})

		if result.IsError {
			t.Fatalf("enqueue with a registered explicit executor failed: %s", daemonResultText(t, result))
		}
		if created := creator.counter.Load(); created != 1 {
			t.Errorf("ad-hoc tasks created = %d, want 1", created)
		}
		if began := beginner.beginCalls.Load(); began != 1 {
			t.Errorf("work sessions begun = %d, want 1", began)
		}
		if rows := localQueue.Count(); rows != 1 {
			t.Errorf("queued rows = %d, want 1", rows)
		}
	})
}
