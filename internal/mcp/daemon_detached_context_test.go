package mcp_test

// Permitted dispatch cleanup must run on a detached, bounded context rather
// than a cancelled request context. Unknown submission outcomes instead hold
// the session because a cancelled request may already have been accepted.
//
// These tests make the request ctx genuinely cancelled mid-submit and use
// fakes that REFUSE work on a cancelled ctx (return ctx.Err() and do NOT
// record the transition), so the assertions observe the real outcome rather
// than merely that a call happened.

import (
	"context"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

// callDaemonToolWithCtx is callDaemonTool with an explicit (cancellable) ctx.
func callDaemonToolWithCtx(t *testing.T, tool *mcp.DaemonTool, ctx context.Context, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "daemon"
	req.Params.Arguments = args
	result, err := tool.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

// ctxAwareBeginner is a WorkSessionBeginner that REFUSES work on a cancelled
// ctx: BeginWorkSession/EndWorkSession return ctx.Err() and record nothing.
// endEffective is therefore true only when the session was actually closed on
// a live ctx — the exact property the fix must establish.
type ctxAwareBeginner struct {
	beginCalls    int
	endCalls      int
	endEffective  bool
	endStatus     string
	endDeadlineOK bool
	beginErr      error
}

func (f *ctxAwareBeginner) BeginWorkSession(ctx context.Context, _ mcp.WorkSessionBegin) (*mcp.WorkSessionRecord, error) {
	f.beginCalls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.beginErr != nil {
		return nil, f.beginErr
	}
	return &mcp.WorkSessionRecord{ID: "sess-1"}, nil
}

func (f *ctxAwareBeginner) EndWorkSession(ctx context.Context, _ string, status string) error {
	f.endCalls++
	if err := ctx.Err(); err != nil {
		return err
	}
	// AC1 also requires a BOUNDED timeout: WithoutCancel alone (no deadline)
	// would pass today's assertions, so record the deadline explicitly.
	if _, ok := ctx.Deadline(); ok {
		f.endDeadlineOK = true
	}
	f.endEffective = true
	f.endStatus = status
	return nil
}

// cancellingEnqueuer cancels the request ctx mid-submit and returns ctx.Err(),
// modelling SubmitTask failing because the request was cancelled.
type cancellingEnqueuer struct {
	guardedExternalFixture
	cancel   context.CancelFunc
	called   bool
	rejected bool
}

func (e *cancellingEnqueuer) SubmitTask(ctx context.Context, _ mcp.EnqueueRequest) error {
	e.called = true
	if e.cancel != nil {
		e.cancel()
	}
	if e.rejected {
		return &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: ctx.Err()}
	}
	return ctx.Err()
}

// ctxAwareRedispatchLifecycle is a DispatchLifecycle that refuses transitions
// on a cancelled ctx, recording effectiveness only for a live ctx.
type ctxAwareRedispatchLifecycle struct {
	mockLifecycle
	escalated         string
	reopenCalls       int
	restoreCalls      int
	restoreEffective  bool
	restoreCtxLive    bool
	restoreDeadlineOK bool
}

func (l *ctxAwareRedispatchLifecycle) EscalatedState() string { return l.escalated }

func (l *ctxAwareRedispatchLifecycle) ReopenForRedispatch(ctx context.Context, _, _, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.reopenCalls++
	return nil
}

func (l *ctxAwareRedispatchLifecycle) RestoreEscalated(ctx context.Context, _, _ string) error {
	l.restoreCalls++
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); ok {
		l.restoreDeadlineOK = true
	}
	l.restoreCtxLive = true
	l.restoreEffective = true
	return nil
}

// TestRedispatchSubmitCancelled_HoldsUncertainSession is AC2:
// cancel the request mid-submit; acceptance is unknown, so the reopened task
// is not restored and the session is held for recovery.
func TestRedispatchSubmitCancelled_HoldsUncertainSession(t *testing.T) {
	lifecycle := &ctxAwareRedispatchLifecycle{
		mockLifecycle: mockLifecycle{processName: "simple-pipeline", status: "escalated"},
		escalated:     "escalated",
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eq := &cancellingEnqueuer{cancel: cancel}
	beginner := &ctxAwareBeginner{}
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
		Enqueuer: eq, LocalEnqueuer: eq,
		DispatchDeps:               &mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle},
		ProcessResolver:            mustResolver(t),
		EscalationProvider:         &workflowEscalationProvider{escalation: &escalation.Escalation{ID: "resume-escalation", TaskID: "resume-task", ExecutorName: "test-exec", Metadata: map[string]string{}}},
		ConsumerLiveness:           LiveTestConsumer(),
		ProjectRoot:                LiveTestProjectRoot(t),
		WorkflowStartStateResolver: &fakeStartStateResolver{answer: mcp.WorkflowStartStateAnswer{StartState: "pending", Source: "initial", ProcessName: "simple-pipeline"}},
		WorkSessionBeginner:        beginner,
	})

	result := callDaemonToolWithCtx(t, tool, ctx, map[string]any{
		"action": "redispatch", "task_id": "resume-task", "model": "gpt-5",
	})
	if !result.IsError {
		t.Fatalf("expected redispatch to fail after ctx cancellation, got: %s", daemonResultText(t, result))
	}
	if !eq.called {
		t.Fatal("SubmitTask was never reached; the test did not exercise the rollback path")
	}
	if lifecycle.restoreCalls != 0 || beginner.endCalls != 0 {
		t.Fatalf("unknown submission compensated or abandoned: restores=%d ends=%d", lifecycle.restoreCalls, beginner.endCalls)
	}
}

func mustResolver(t *testing.T) *process.ProcessResolver {
	t.Helper()
	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"simple-pipeline": processfixture.SimplePipelineProcessYAML,
	})
	resolver, err := process.NewProcessResolver(context.Background(), t.TempDir(), provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	return resolver
}

// A definite rejection permits abandonment even when the request was cancelled.
func TestEnqueueSubmitRejectedAfterCancellation_AbandonsSessionOnLiveCtx(t *testing.T) {
	reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test", Adapter: "test"}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eq := &cancellingEnqueuer{cancel: cancel, rejected: true}
	beginner := &ctxAwareBeginner{}
	tool := newAdhocDaemonTool(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(),
		LocalEnqueuer:       eq,
		WorkSessionBeginner: beginner,
	})
	result := callDaemonToolWithCtx(t, tool, ctx, map[string]any{
		"action":     "enqueue",
		"prompt":     "do the thing",
		"project_id": "test-project",
	})
	if !result.IsError {
		t.Fatalf("expected enqueue to fail after ctx cancellation, got: %s", daemonResultText(t, result))
	}
	if !eq.called {
		t.Fatal("SubmitTask was never reached")
	}
	if !beginner.endEffective || beginner.endStatus != mcp.WorkSessionStatusAbandoned {
		t.Errorf("enqueue session abandonment NOT recorded on a live ctx (endCalls=%d effective=%v status=%q); the row lingers active",
			beginner.endCalls, beginner.endEffective, beginner.endStatus)
	}
	if !beginner.endDeadlineOK {
		t.Errorf("enqueue EndWorkSession ctx carried NO deadline: AC1 requires a BOUNDED timeout, not bare WithoutCancel")
	}
}
