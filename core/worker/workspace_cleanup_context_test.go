package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type deadlineWorkspaceProvider struct {
	wfMockProvisioner
	t                      *testing.T
	dispositions, cleanups int
}

func (p *deadlineWorkspaceProvider) assertContext(ctx context.Context) {
	p.t.Helper()
	deadline, ok := ctx.Deadline()
	if !ok {
		p.t.Fatal("workspace operation has no deadline")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > 30*time.Second {
		p.t.Fatalf("workspace deadline is outside the cleanup budget: %s", remaining)
	}
	if ctx.Err() != nil {
		p.t.Fatalf("workspace operation inherited cancellation: %v", ctx.Err())
	}
}
func (p *deadlineWorkspaceProvider) RecordWorkspaceDisposition(ctx context.Context, _ *executor.Workspace, _ string) error {
	p.assertContext(ctx)
	p.dispositions++
	return nil
}
func (p *deadlineWorkspaceProvider) Cleanup(ctx context.Context, _ *executor.Workspace) error {
	p.assertContext(ctx)
	p.cleanups++
	// Assert the caller's deadline rather than waiting for its full budget. A
	// shorter provider-local child lets the blocking operation finish quickly.
	blocked, cancel := context.WithTimeout(ctx, time.Millisecond)
	defer cancel()
	<-blocked.Done()
	return blocked.Err()
}

func TestWorkspaceFailureOperationsHaveDetachedDeadline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, path := range []string{"finish-cleanup", "finish-hold", "inspection", "partial-interrupted", "partial-refused", "partial-cleanup"} {
		t.Run(path, func(t *testing.T) {
			provider := &deadlineWorkspaceProvider{t: t}
			ws := &executor.Workspace{RootDir: t.TempDir()}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			backend := &partialWorkspaceBackend{}
			runner := NewWorkflowRunner(backend, nil, provider, nil)
			runner.workspaceRecovery = executor.NewWorkspaceRecoveryState(false)
			lease := &executor.TaskLease{Run: fixtureRun("token", "1"), LeaseGeneration: "1", TaskID: "task", LeaseToken: "token"}
			finalizer := runner.newFinalizer(ctx, lease)
			finalizer.SetWorkspace(ws)
			reason := workflowFailureReason(errors.New("allocation failed"))
			request := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: reason}, AcceptedResult: &executor.HandledRunError{Reason: reason}, CleanupErrorsFatal: true}
			var err error
			switch path {
			case "finish-cleanup":
				reportCtx, prepareErr := finalizer.Prepare(ctx, request)
				if prepareErr != nil {
					t.Fatal(prepareErr)
				}
				cancel()
				err = finalizer.Finalize(reportCtx, request)
			case "finish-hold", "inspection":
				cancel()
				dispositionCtx, release := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				if path == "inspection" {
					err = runner.workspaceRecovery.PreserveInspection(dispositionCtx, provider, ws)
				} else {
					err = runner.workspaceRecovery.Hold(dispositionCtx, provider, ws)
				}
				release()
			case "partial-interrupted":
				cancel()
				err = finalizer.HoldUnreported(ctx, context.Canceled)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("interruption = %v", err)
				}
			case "partial-refused":
				backend.failErr = errors.New("report refused")
				err = finalizer.Finalize(ctx, request)
				var refusal *executor.TerminalReportError
				if !errors.As(err, &refusal) {
					t.Fatalf("refusal = %v", err)
				}
			case "partial-cleanup":
				err = finalizer.Finalize(ctx, request)
			}
			cleanup := path == "finish-cleanup" || path == "partial-cleanup"
			if cleanup {
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("blocking cleanup = %v", err)
				}
				if provider.cleanups != 1 {
					t.Fatalf("cleanups = %d", provider.cleanups)
				}
			} else if provider.cleanups != 0 {
				t.Fatalf("hold cleaned workspace: %d", provider.cleanups)
			}
			if provider.dispositions != 1 {
				t.Fatalf("dispositions = %d", provider.dispositions)
			}
			if (path == "inspection" || path == "finish-hold") && err != nil {
				t.Fatal(err)
			}
		})
	}
}
