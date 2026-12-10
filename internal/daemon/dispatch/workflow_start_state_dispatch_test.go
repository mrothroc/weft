//go:build unix

package dispatch_test

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type dispatchStartResolver func(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error)

func (f dispatchStartResolver) ResolveWorkflowStartState(ctx context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
	return f(ctx, req)
}

type replayStartStateQueue struct {
	*safetyQueue
	submitCalls int
}

func (q *replayStartStateQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	q.submitCalls++
	return q.safetyQueue.SubmitGuarded(ctx, p)
}

func TestEnqueueReplayCancelledTaskSealsWithoutProviderCall(t *testing.T) {
	checkEnqueueReplayStartState(t, "cancelled", nil, dispatch.SubmissionRejected, 0)
}

func TestEnqueueReplayActiveTaskSubmits(t *testing.T) {
	checkEnqueueReplayStartState(t, "pending", nil, dispatch.SubmissionAccepted, 1)
}

func TestEnqueueReplayStartStateErrorHoldsAdmission(t *testing.T) {
	checkEnqueueReplayStartState(t, "pending", errors.New("start-state read failed"), dispatch.SubmissionUnknown, 0)
}

func checkEnqueueReplayStartState(t *testing.T, liveStatus string, resolverErr error, want dispatch.SubmissionDisposition, wantCalls int) {
	t.Helper()
	ctx := t.Context()
	deps, _, queue := safetyFixture(t)
	probe := deps.Hydration.Lifecycle.(*redispatchProbe)
	probe.status = "pending"
	countingQueue := &replayStartStateQueue{safetyQueue: queue}
	deps.Enqueuer = countingQueue
	input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Model: "model", Executor: "engine", AdmissionKey: "replay-start-state"}
	admitted := false
	resolverCalls := 0
	deps.WorkflowStartStateResolver = dispatchStartResolver(func(_ context.Context, req dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
		resolverCalls++
		if req.TaskID != input.TaskID || req.Status == nil || *req.Status != probe.status || req.RecordedState != nil {
			t.Fatalf("unexpected start-state request: %+v (live status %q)", req, probe.status)
		}
		if *req.Status == "cancelled" {
			return dispatch.WorkflowStartStateAnswer{}, daemonproto.ErrorWithKindAndReason(
				daemonproto.CodeWorkflowStartDeclined, "cancelled has no workflow entry",
				daemonproto.ErrorKindWorkflowStartDeclined, daemonproto.DeclineReasonNoReachableEntry,
			)
		}
		if admitted && resolverErr != nil {
			return dispatch.WorkflowStartStateAnswer{}, resolverErr
		}
		return dispatch.WorkflowStartStateAnswer{StartState: "pending", ProcessName: "simple-pipeline"}, nil
	})
	creator, err := dispatch.NewService(deps).PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer creator.FinalizeSession(ctx)
	admitted = true
	probe.status = liveStatus
	if liveStatus == "cancelled" {
		queue.set(testSubmissionRefusal{errors.New("task_state_unavailable")})
	}
	replay, err := dispatch.NewService(deps).PrepareEnqueue(ctx, input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if resolverCalls != 1 {
		t.Fatalf("start-state calls before replay Submit = %d, want 1", resolverCalls)
	}
	out, submitErr := replay.Submit(ctx)
	replay.FinalizeSession(ctx)

	if countingQueue.submitCalls != wantCalls {
		t.Errorf("SubmitGuarded calls = %d, want %d", countingQueue.submitCalls, wantCalls)
	}
	if resolverCalls != 2 {
		t.Errorf("start-state calls after replay Submit = %d, want 2", resolverCalls)
	}
	if out.SubmissionOutcome != want {
		t.Errorf("submission outcome = %q, want %q (error: %v)", out.SubmissionOutcome, want, submitErr)
	}
	wantErr := resolverErr
	if want == dispatch.SubmissionRejected {
		wantErr = dispatch.ErrAdmissionRejected
	}
	if !errors.Is(submitErr, wantErr) {
		t.Errorf("submission error = %v, want %v", submitErr, wantErr)
	}
	view, err := deps.AdmissionJournal.InspectRecovery(ctx, admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	if err != nil {
		t.Fatal(err)
	}
	wantSealed := want == dispatch.SubmissionRejected
	if view.Submission.Sealed != wantSealed || view.Submission.Compensated() != wantSealed {
		t.Errorf("journal sealed = %t, compensated = %t, want both %t", view.Submission.Sealed, view.Submission.Compensated(), wantSealed)
	}
}

func TestDispatchStartStateFailureHasNoSubmissionEffects(t *testing.T) {
	for _, entry := range []string{"enqueue", "redispatch", "dispatch/pool", "dispatch/adhoc"} {
		for _, kind := range []string{"unavailable", "missing", "unknown"} {
			t.Run(entry+"/"+kind, func(t *testing.T) {
				deps, probe, prepare := deadlineFixture(t, entry)
				calls := 0
				failure := errors.New("unknown mapping failure")
				wantCalls := 1
				switch kind {
				case "unavailable":
					failure = daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartUnavailableError{Message: "temporary"})
					wantCalls = 3
				case "missing":
					failure = daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartTaskNotFoundError{Message: "missing"})
				}
				deps.WorkflowStartStateResolver = dispatchStartResolver(func(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
					calls++
					return dispatch.WorkflowStartStateAnswer{}, failure
				})
				_, err := prepare(t.Context(), dispatch.NewService(deps))
				if err == nil || calls != wantCalls || !errors.Is(err, failure) {
					t.Fatalf("failure did not survive service entry: calls=%d err=%v", calls, err)
				}
				for _, effect := range []string{"begin", "reopen", "submit", "upload"} {
					if probe.seen[effect] != 0 {
						t.Fatalf("failed mapping performed %s", effect)
					}
				}
				if len(probe.requests) != 0 {
					t.Fatal("failed mapping submitted work")
				}
			})
		}
	}
}

func TestDispatchStartStateRecoverySubmitsOnce(t *testing.T) {
	for _, entry := range []string{"enqueue", "redispatch", "dispatch/pool", "dispatch/adhoc"} {
		t.Run(entry, func(t *testing.T) {
			deps, probe, prepare := deadlineFixture(t, entry)
			calls := 0
			answer := dispatch.WorkflowStartStateAnswer{StartState: "pending", ProcessName: "simple-pipeline"}
			if probe.start != nil {
				var err error
				answer, err = probe.start.ResolveWorkflowStartState(t.Context(), dispatch.WorkflowStartStateRequest{})
				if err != nil {
					t.Fatal(err)
				}
			}
			deps.WorkflowStartStateResolver = dispatchStartResolver(func(context.Context, dispatch.WorkflowStartStateRequest) (dispatch.WorkflowStartStateAnswer, error) {
				calls++
				if calls == 1 {
					if probe.seen["begin"] != 0 || probe.seen["submit"] != 0 {
						t.Fatal("effect preceded recovered mapping")
					}
					return dispatch.WorkflowStartStateAnswer{}, daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartUnavailableError{Message: "temporary"})
				}
				return answer, nil
			})
			prepared, err := prepare(t.Context(), dispatch.NewService(deps))
			if err != nil {
				t.Fatal(err)
			}
			defer prepared.finalize(t.Context())
			if err := prepared.submit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if calls != 2 {
				t.Fatalf("recovery calls=%d", calls)
			}
			if entry != "dispatch/adhoc" && len(probe.requests) != 1 {
				t.Fatalf("recovery submitted %d requests", len(probe.requests))
			}
		})
	}
}
