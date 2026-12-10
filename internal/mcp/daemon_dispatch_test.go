package mcp

import (
	"context"
	"strings"
	"sync"
	"testing"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/internal/testutil/receiptprovider"

	"wefthq.dev/weft/internal/executor"
)

// captureEnqueuer records the EnqueueRequest handed to SubmitTask so tests can
// assert that DispatchParams flow through DispatchTask -> handleEnqueue onto the
// wire request.
type captureEnqueuer struct {
	receiptOnce sync.Once
	receipts    *receiptprovider.Provider
	got         *EnqueueRequest
}

func (c *captureEnqueuer) SubmitTask(_ context.Context, req EnqueueRequest) error {
	r := req
	c.got = &r
	return nil
}

type stubDispatchHydrator struct{}

func (stubDispatchHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*executor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &executor.Quest{Task: executor.TaskIdentity{ID: taskID, Title: "dispatch unit"}}, nil
}

type stubDispatchLifecycle struct{}

func (stubDispatchLifecycle) Get(_ context.Context, taskID string) (*DispatchTask, error) {
	return &DispatchTask{ID: taskID}, nil
}

func (stubDispatchLifecycle) ProjectProcessNameForTask(_ context.Context, _ string) (string, error) {
	return "", nil
}

func (stubDispatchLifecycle) ReopenForRedispatch(_ context.Context, _, _, _ string) error {
	return nil
}

func (stubDispatchLifecycle) RestoreEscalated(_ context.Context, _, _ string) error {
	return nil
}

func (stubDispatchLifecycle) EscalatedState() string {
	return ""
}

func allowDispatchPrerequisitePolicy(_ context.Context, _ DispatchTask, _ bool) (PrerequisiteResult, error) {
	return PrerequisiteResult{MayBegin: true}, nil
}

func newDispatchTestTool(t *testing.T, enq TaskEnqueuer) *DaemonTool {
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("noop", func(executor.ExecutorConfig) (executor.Executor, error) {
		return executor.NewMockExecutor(), nil
	})
	_ = reg.LoadFromConfig([]executor.ExecutorConfig{{Name: "codex", Adapter: "noop"}})
	dispatchDeps := DispatchDeps{Hydrator: stubDispatchHydrator{}, Lifecycle: stubDispatchLifecycle{}}
	return NewDaemonToolWithDeps(reg, DaemonToolDeps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(),
		LocalEnqueuer:      enq,
		DispatchDeps:       &dispatchDeps,
		PrerequisitePolicy: allowDispatchPrerequisitePolicy,
	})
}

// TestDispatchTaskMapsParamsAndReturnsText proves the shared dispatch seam maps
// typed DispatchParams onto the enqueue request and returns the handler's
// rendered success text — reusing handleEnqueue rather than a duplicate path.
func TestDispatchTaskMapsParamsAndReturnsText(t *testing.T) {
	cap := &captureEnqueuer{}
	tool := newDispatchTestTool(t, cap)

	out, err := tool.DispatchTask(context.Background(), DispatchParams{
		TaskID:   "task-123",
		Executor: "codex",
		Force:    true,
		Workflow: "simple-pipeline",
	})
	if err != nil {
		t.Fatalf("DispatchTask returned error: %v", err)
	}
	if !strings.Contains(out, "enqueued") {
		t.Fatalf("DispatchTask output = %q, want it to contain \"enqueued\"", out)
	}
	if cap.got == nil {
		t.Fatal("SubmitTask was never called")
	}
	if cap.got.TaskID != "task-123" {
		t.Fatalf("enqueued TaskID = %q, want task-123", cap.got.TaskID)
	}
	if cap.got.RequiredEngine != "codex" {
		t.Fatalf("enqueued RequiredEngine = %q, want codex", cap.got.RequiredEngine)
	}
}

// TestDispatchTaskPropagatesHandlerError proves an IsError result from the
// enqueue handler surfaces to the caller as a Go error carrying the message,
// so non-MCP surfaces (the CLI) can propagate it and exit non-zero.
func TestDispatchTaskPropagatesHandlerError(t *testing.T) {
	// No enqueuer and no hydration wired: handleEnqueue rejects with an error
	// result rather than panicking.
	tool := NewDaemonTool(executor.NewExecutorRegistry())

	_, err := tool.DispatchTask(context.Background(), DispatchParams{TaskID: "task-x"})
	if err == nil {
		t.Fatal("DispatchTask returned nil error for an unavailable enqueuer, want an error")
	}
}

// TestDispatchTaskNilReceiver guards the defensive nil path.
func TestDispatchTaskNilReceiver(t *testing.T) {
	var tool *DaemonTool
	if _, err := tool.DispatchTask(context.Background(), DispatchParams{TaskID: "x"}); err == nil {
		t.Fatal("nil DaemonTool.DispatchTask returned nil error, want an error")
	}
}

// TestDispatchTask_NilHydratorFailsClosed guards the panic regression where the
// task-id enqueue path dereferenced t.dispatch.hydration.Hydrator after guarding
// only that the hydration pointer itself was non-nil. The CLI composition always
// passes a non-nil *DispatchDeps, so a nil Hydrator field slipped past the guard
// and SIGSEGV'd. A nil Hydrator must fail closed with a clear error, never panic.
func TestDispatchTask_NilHydratorFailsClosed(t *testing.T) {
	reg := executor.NewExecutorRegistry()
	reg.RegisterAdapter("noop", func(executor.ExecutorConfig) (executor.Executor, error) {
		return executor.NewMockExecutor(), nil
	})
	_ = reg.LoadFromConfig([]executor.ExecutorConfig{{Name: "codex", Adapter: "noop"}})

	// Non-nil DispatchDeps pointer with a nil Hydrator field — exactly the CLI
	// cloud-mode composition shape that used to panic.
	dispatchDeps := DispatchDeps{Hydrator: nil, Lifecycle: stubDispatchLifecycle{}}
	tool := NewDaemonToolWithDeps(reg, DaemonToolDeps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(),
		LocalEnqueuer:      &captureEnqueuer{},
		DispatchDeps:       &dispatchDeps,
		PrerequisitePolicy: allowDispatchPrerequisitePolicy,
	})

	// task-id path (not --prompt): this is the branch that dereferenced nil.
	_, err := tool.DispatchTask(context.Background(), DispatchParams{TaskID: "task-nil-hydrator", Workflow: "simple-pipeline", Executor: "codex"})
	if err == nil {
		t.Fatal("DispatchTask with a nil Hydrator returned nil error, want a clear fail-closed error")
	}
	if !strings.Contains(err.Error(), "hydrator") {
		t.Fatalf("DispatchTask error = %q, want it to mention the missing hydrator", err.Error())
	}
	// Reaching this assertion at all (no SIGSEGV) is the no-panic evidence.
}
