package worker

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type cleanupDeadlineProbe struct {
	wfMockProvisioner
	check func(context.Context)
}

func (p *cleanupDeadlineProbe) Cleanup(ctx context.Context, _ *executor.Workspace) error {
	p.check(ctx)
	return nil
}
func TestWorkflowCleanupHasBoundedDetachedContext(t *testing.T) {
	binding := executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: executor.LeaseRef{Token: "token"}}
	ctx := executor.WithLeaseBinding(context.Background(), binding)
	cleaned := false
	p := &cleanupDeadlineProbe{check: func(ctx context.Context) {
		cleaned = true
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 31*time.Second || ctx.Err() != nil {
			t.Errorf("workflow cleanup has no bounded detached context: deadline=%v present=%v err=%v", deadline, ok, ctx.Err())
		}
		got, ok := executor.LeaseBindingFromContext(ctx)
		if !ok || !got.Equal(binding) {
			t.Error("cleanup lost lease binding")
		}
	}}
	engine := &wfMockEngine{output: gate.StageOutput{Data: "output"}}
	w := NewWorkflowRunner(&wfMockBackend{}, func(string) (executor.RuntimeEngine, error) { return engine, nil }, p, &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
		return approveResult(names[0]), nil
	}})
	lease := newTestLease("software-engineering", "in_progress", "completed")
	if err := w.RunWorkflow(ctx, &lease); err != nil {
		t.Fatal(err)
	}
	if !cleaned {
		t.Fatal("healthy workflow never cleaned workspace")
	}
}
