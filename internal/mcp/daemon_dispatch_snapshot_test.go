package mcp_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

// The daemon re-reads the dispatch-bounding settings (worker.allow_cross_directory
// and execution_timeout) ONCE per dispatch through a DispatchConfigSource, so an
// edit to daemon.yaml governs the NEXT dispatch with no restart. These tests drive
// the tool through NewDaemonToolWithDeps (the production wiring seam) and assert
// the value captured on the enqueued contract, plus fail-closed behavior when the
// re-read fails.

const snapshotWorkflowYAML = "# preserve these bytes\nprocess: {name: availability}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"

// fixedSource returns one immutable snapshot per call, recording how many times
// it was called so a test can pin "exactly once per dispatch".
func fixedSource(calls *atomic.Int32, snap mcp.DispatchConfigSnapshot, err error) mcp.DispatchConfigSource {
	return func() (mcp.DispatchConfigSnapshot, error) {
		if calls != nil {
			calls.Add(1)
		}
		return snap, err
	}
}

// newSnapshotEnqueueTool wires a LOCAL enqueue tool whose source is the supplied
// per-dispatch config source and whose enqueuer captures the contract.
func newSnapshotEnqueueTool(t *testing.T, reg *executor.ExecutorRegistry, source mcp.DispatchConfigSource, enqueuer *mockEnqueuer) *mcp.DaemonTool {
	return newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:             enqueuer,
		LocalEnqueuer:        enqueuer,
		DispatchDeps:         &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		DispatchConfigSource: source,
	})
}

// newSnapshotRedispatchTool mirrors redispatchToolWithTimeout but wires a
// DispatchConfigSource instead of a boot ExecutionTimeout value.
func newSnapshotRedispatchTool(t *testing.T, source mcp.DispatchConfigSource, enqueuer *mockEnqueuer) *mcp.DaemonTool {
	t.Helper()

	root := t.TempDir()
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(snapshotWorkflowYAML), 0o600); err != nil {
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
	return newReceiptDaemonTool(reg, mcp.DaemonToolDeps{
		Enqueuer:             enqueuer,
		LocalEnqueuer:        enqueuer,
		ConsumerLiveness:     LiveTestConsumer(),
		ProjectRoot:          LiveTestProjectRoot(t),
		DispatchDeps:         &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: &recordingLifecycle{mockLifecycle: mockLifecycle{processName: "default"}}},
		ProcessResolver:      resolver,
		EscalationProvider:   provider,
		DispatchConfigSource: source,
	})
}

// TestDispatchSnapshot_TimeoutFollowsMidSessionEdit is AC: two dispatches across
// an edit see 1m30s then 7m0s — the edited file governs the second dispatch
// without a restart.
func TestDispatchSnapshot_TimeoutFollowsMidSessionEdit(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})

	enqueuer := &mockEnqueuer{}
	timeout := 90 * time.Second
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:      enqueuer,
		LocalEnqueuer: enqueuer,
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		DispatchConfigSource: func() (mcp.DispatchConfigSnapshot, error) {
			return mcp.DispatchConfigSnapshot{AllowCrossDirectory: false, ExecutionTimeout: timeout}, nil
		},
	})

	if result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "task_id": "task-a", "workflow": "simple-pipeline", "executor": "test"}); result.IsError {
		t.Fatalf("dispatch A returned error: %s", daemonResultText(t, result))
	}
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "1m30s" {
		t.Fatalf("dispatch A contract execution_timeout = %q, want 1m30s", got)
	}

	timeout = 7 * time.Minute // the operator edits daemon.yaml on disk
	if result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "task_id": "task-b", "workflow": "simple-pipeline", "executor": "test"}); result.IsError {
		t.Fatalf("dispatch B returned error: %s", daemonResultText(t, result))
	}
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "7m0s" {
		t.Fatalf("dispatch B contract execution_timeout = %q, want 7m0s (the edit must govern)", got)
	}
}

// TestDispatchSnapshot_PermissionFollowsMidSessionEdit pins both directions of
// the permission: allowing admits the cross-directory dispatch, denying refuses
// it with the documented message.
func TestDispatchSnapshot_PermissionFollowsMidSessionEdit(t *testing.T) {
	const refusal = "cross-directory enqueue is disabled in daemon config"

	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	enqueuer := &mockEnqueuer{}
	allow := true
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:      enqueuer,
		LocalEnqueuer: enqueuer,
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		DispatchConfigSource: func() (mcp.DispatchConfigSnapshot, error) {
			return mcp.DispatchConfigSnapshot{AllowCrossDirectory: allow, ExecutionTimeout: 90 * time.Second}, nil
		},
	})
	args := map[string]any{"action": "enqueue", "task_id": "task-x", "workflow": "simple-pipeline", "executor": "test", "target_root": "/some/other/root"}

	// Allowed: the cross-directory refusal must NOT fire.
	if result := callDaemonTool(t, tool, args); result.IsError && strings.Contains(daemonResultText(t, result), refusal) {
		t.Fatalf("cross-directory dispatch was refused while config allowed it: %s", daemonResultText(t, result))
	}

	allow = false // the operator revokes the permission on disk
	if result := callDaemonTool(t, tool, args); !result.IsError || !strings.Contains(daemonResultText(t, result), refusal) {
		t.Fatalf("cross-directory dispatch was NOT refused after the config denied it: isError=%v text=%s", result.IsError, daemonResultText(t, result))
	}

	allow = true // and restoring it must take effect without a restart
	if result := callDaemonTool(t, tool, args); result.IsError && strings.Contains(daemonResultText(t, result), refusal) {
		t.Fatalf("cross-directory refusal persisted after the config re-allowed it: %s", daemonResultText(t, result))
	}
}

// TestDispatchSnapshot_SourceCalledExactlyOncePerDispatch pins the snapshotted
// rule: the source runs once per dispatch, and the contract carries the value of
// that dispatch's single call — even when the source changes on every call.
func TestDispatchSnapshot_SourceCalledExactlyOncePerDispatch(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	enqueuer := &mockEnqueuer{}

	var calls atomic.Int32
	source := func() (mcp.DispatchConfigSnapshot, error) {
		n := calls.Add(1)
		return mcp.DispatchConfigSnapshot{AllowCrossDirectory: true, ExecutionTimeout: time.Duration(n) * time.Minute}, nil
	}
	tool := newSnapshotEnqueueTool(t, reg, source, enqueuer)

	if result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "task_id": "task-1", "workflow": "simple-pipeline", "executor": "test"}); result.IsError {
		t.Fatalf("dispatch 1 returned error: %s", daemonResultText(t, result))
	}
	if calls.Load() != 1 {
		t.Fatalf("source calls after one dispatch = %d, want exactly 1", calls.Load())
	}
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "1m0s" {
		t.Fatalf("contract execution_timeout = %q, want 1m0s (the value of this dispatch's single call)", got)
	}

	if result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "task_id": "task-2", "workflow": "simple-pipeline", "executor": "test"}); result.IsError {
		t.Fatalf("dispatch 2 returned error: %s", daemonResultText(t, result))
	}
	if calls.Load() != 2 {
		t.Fatalf("source calls after two dispatches = %d, want exactly 2", calls.Load())
	}
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "2m0s" {
		t.Fatalf("second contract execution_timeout = %q, want 2m0s", got)
	}
}

// TestDispatchSnapshot_FailsClosedOnSourceError is the security rule: inability
// to evaluate the config refuses the dispatch and enqueues NOTHING. Covered on
// the enqueue path.
func TestDispatchSnapshot_FailsClosedOnSourceError(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	enqueuer := &mockEnqueuer{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProcessResolver: newTestProcessResolver(t), ProjectRoot: t.TempDir(),
		Enqueuer:      enqueuer,
		LocalEnqueuer: enqueuer,
		DispatchDeps:  &mcp.DispatchDeps{Hydrator: enqueuePrereqHydrator{}},
		DispatchConfigSource: func() (mcp.DispatchConfigSnapshot, error) {
			return mcp.DispatchConfigSnapshot{}, errors.New("yaml: line 1: could not find expected ':'")
		},
	})

	result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "task_id": "task-1", "workflow": "simple-pipeline", "executor": "test"})
	if !result.IsError {
		t.Fatal("dispatch with a failing config source was not refused")
	}
	text := daemonResultText(t, result)
	if !strings.Contains(text, daemonConfigFileNameForTest) {
		t.Errorf("refusal %q does not name %s", text, daemonConfigFileNameForTest)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("enqueuer saw a submission despite the refusal: %+v", enqueuer.lastReq)
	}
}

// TestDispatchSnapshot_RedispatchFailsClosedOnSourceError covers the redispatch
// path with the same fail-closed rule.
func TestDispatchSnapshot_RedispatchFailsClosedOnSourceError(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	tool := newSnapshotRedispatchTool(t, func() (mcp.DispatchConfigSnapshot, error) {
		return mcp.DispatchConfigSnapshot{}, errors.New("permission denied reading daemon.yaml")
	}, enqueuer)

	result := callDaemonTool(t, tool, map[string]any{"action": "redispatch", "task_id": "resume-task", "model": "gpt-5"})
	if !result.IsError {
		t.Fatal("redispatch with a failing config source was not refused")
	}
	if !strings.Contains(daemonResultText(t, result), daemonConfigFileNameForTest) {
		t.Errorf("redispatch refusal %q does not name %s", daemonResultText(t, result), daemonConfigFileNameForTest)
	}
	if enqueuer.lastReq.TaskID != "" {
		t.Errorf("redispatch enqueued despite the refusal: %+v", enqueuer.lastReq)
	}
}

// TestDispatchSnapshot_RedispatchFollowsSource pins that the redispatch contract
// also carries the snapshot value.
func TestDispatchSnapshot_RedispatchFollowsSource(t *testing.T) {
	enqueuer := &mockEnqueuer{}
	calls := &atomic.Int32{}
	tool := newSnapshotRedispatchTool(t, fixedSource(calls, mcp.DispatchConfigSnapshot{AllowCrossDirectory: true, ExecutionTimeout: 7 * time.Minute}, nil), enqueuer)

	if result := callDaemonTool(t, tool, map[string]any{"action": "redispatch", "task_id": "resume-task", "model": "gpt-5"}); result.IsError {
		t.Fatalf("redispatch returned error: %s", daemonResultText(t, result))
	}
	if got := enqueuer.lastReq.Contract.ExecutionTimeout; got != "7m0s" {
		t.Fatalf("redispatch contract execution_timeout = %q, want 7m0s", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("source calls = %d, want exactly 1", calls.Load())
	}
}

// daemonConfigFileNameForTest is the file name the refusal must name. Kept as a
// literal so the test fails if the message loses the actionable file reference.
const daemonConfigFileNameForTest = "daemon.yaml"
