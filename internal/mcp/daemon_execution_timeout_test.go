package mcp_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

// The per-attempt execution cap is carried on the enqueue contract and enforced
// by core/executor. It used to be a hardcoded (30 * time.Minute).String()
// literal duplicated across the enqueue and redispatch handlers, which could
// drift apart. These tests pin that BOTH sites read ONE configured value, and
// that an unset value falls back to the documented default rather than silently
// removing the cap.

const redispatchWorkflowYAML = "# preserve these bytes\nprocess: {name: availability}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"

// redispatchToolWithTimeout builds a DaemonTool whose redispatch path resolves a
// project workflow and enqueues locally, with the given ExecutionTimeout
// dependency wired through DaemonToolDeps (the same seam app wiring uses).
func redispatchToolWithTimeout(t *testing.T, executionTimeout time.Duration, enqueuer *mockEnqueuer) *mcp.DaemonTool {
	t.Helper()

	root := t.TempDir()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(redispatchWorkflowYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	provider := &workflowEscalationProvider{escalation: &escalation.Escalation{
		ID: "resume-escalation", TaskID: "resume-task", ExecutorName: "test-exec",
		Metadata: map[string]string{"workflow_state": "checked"},
	}}
	deps := mcp.DaemonToolDeps{
		Enqueuer:      enqueuer,
		LocalEnqueuer: enqueuer,
		// Not the guard under test; a live consumer lets redispatch reach the
		// contract construction this test pins.
		ConsumerLiveness:   LiveTestConsumer(),
		ProjectRoot:        LiveTestProjectRoot(t),
		DispatchDeps:       &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &recordingLifecycle{mockLifecycle: mockLifecycle{processName: "default"}}},
		ProcessResolver:    resolver,
		EscalationProvider: provider,
		ExecutionTimeout:   executionTimeout,
	}
	return newReceiptDaemonTool(reg, deps)
}

func TestEnqueueContractExecutionTimeoutIsOneConfiguredValue(t *testing.T) {
	const configured = 90 * time.Second

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})

	// Local enqueue path.
	localEnqueuer := &enqueueTestEnqueuer{}
	enqueueTool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		DispatchDeps:     &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		Enqueuer:         localEnqueuer,
		LocalEnqueuer:    localEnqueuer,
		ExecutionTimeout: configured,
	})
	if result := callDaemonTool(t, enqueueTool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
	}); result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}
	if got := localEnqueuer.lastReq.Contract.ExecutionTimeout; got != configured.String() {
		t.Errorf("enqueue contract execution_timeout = %q, want %q", got, configured.String())
	}

	// Redispatch path — the second historical copy of the literal.
	redispatchEnqueuer := &mockEnqueuer{}
	rdTool := redispatchToolWithTimeout(t, configured, redispatchEnqueuer)
	if result := callDaemonTool(t, rdTool, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	}); result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	if got := redispatchEnqueuer.lastReq.Contract.ExecutionTimeout; got != configured.String() {
		t.Errorf("redispatch contract execution_timeout = %q, want %q", got, configured.String())
	}
}

// TestEnqueueContractExecutionTimeoutUnsetUsesDocumentedDefault pins that a zero
// (unset) dependency yields the same documented default the daemon config
// documents, so the tool's fallback cannot drift from DefaultConfig.
func TestEnqueueContractExecutionTimeoutUnsetUsesDocumentedDefault(t *testing.T) {
	want := daemon.DefaultConfig().ExecutionTimeout.String()

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	localEnqueuer := &enqueueTestEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		Enqueuer:      localEnqueuer,
		LocalEnqueuer: localEnqueuer,
		// ExecutionTimeout deliberately unset.
	})
	if result := callDaemonTool(t, tool, map[string]any{
		"action":   "enqueue",
		"task_id":  "task-existing",
		"workflow": "simple-pipeline",
		"executor": "test",
	}); result.IsError {
		t.Fatalf("enqueue returned error: %s", daemonResultText(t, result))
	}
	if got := localEnqueuer.lastReq.Contract.ExecutionTimeout; got != want {
		t.Errorf("enqueue contract execution_timeout with unset dep = %q, want the documented default %q", got, want)
	}
	if want == "" || want == "0s" {
		t.Fatalf("documented default is not a positive duration: %q", want)
	}
}
