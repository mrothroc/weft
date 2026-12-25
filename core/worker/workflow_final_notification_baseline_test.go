package worker

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type workflowNotificationBaselineSource struct {
	*workflowContractBackend
	entry    func(context.Context, string, string) error
	progress func(context.Context, int, string) error
}

func (s *workflowNotificationBaselineSource) EnterWorkflowState(ctx context.Context, token, from, to string) error {
	if err := s.workflowContractBackend.EnterWorkflowState(ctx, token, from, to); err != nil {
		return err
	}
	return s.entry(ctx, from, to)
}

func (s *workflowNotificationBaselineSource) Progress(ctx context.Context, token string, percentage int, message string) error {
	if err := s.workflowContractBackend.Progress(ctx, token, percentage, message); err != nil {
		return err
	}
	return s.progress(ctx, percentage, message)
}

func TestWorkflowFinalNotificationBaseline(t *testing.T) {
	t.Run("final_entry", func(t *testing.T) {
		for _, path := range []string{"initial", "traversed", "refused", "unknown", "progress_refused", "progress_unknown"} {
			t.Run(path, func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				if path == "initial" {
					f.lease.Workflow.StartState = "checked"
					f.lease.Workflow.ProcessYAML = strings.SplitN(f.lease.Workflow.ProcessYAML, "gate_bindings:", 2)[0]
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				cause := errors.New("state notification response lost")
				var prepared *preparedDelivery
				var deadline time.Time
				entries := 0
				finalProgress := 0
				source := &workflowNotificationBaselineSource{workflowContractBackend: f.backend}
				source.progress = func(ctx context.Context, _ int, message string) error {
					var state map[string]string
					if err := json.Unmarshal([]byte(message), &state); err != nil {
						t.Fatalf("workflow progress message=%q: %v", message, err)
					}
					if state["workflow_state"] != "checked" {
						return nil
					}
					finalProgress++
					f.trace.add("final-progress")
					if ctx.Value(deliveryCapabilityKey{}) != prepared {
						t.Fatal("progress replaced the final notification window")
					}
					if path == "progress_refused" {
						return &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: cause}
					}
					if path == "progress_unknown" {
						return cause
					}
					return nil
				}
				source.entry = func(ctx context.Context, from, to string) error {
					if to != "checked" {
						return nil
					}
					entries++
					wantFrom := "working"
					if path == "initial" {
						wantFrom = ""
					}
					if from != wantFrom {
						t.Fatalf("final edge=%s->%s want from=%s", from, to, wantFrom)
					}
					prepared, _ = ctx.Value(deliveryCapabilityKey{}).(*preparedDelivery)
					if prepared == nil {
						t.Fatal("final entry preceded terminal preparation")
					}
					deadline, _ = ctx.Deadline()
					if deadline.IsZero() || time.Until(deadline) > executor.TerminalDrainBudget {
						t.Fatalf("final entry lacks bounded window: %v", deadline)
					}
					if prepared.deadline.Before(deadline) || time.Until(prepared.deadline) > 3*executor.TerminalDrainBudget {
						t.Fatal("invalid phase deadline")
					}
					deadline = prepared.deadline
					cancel()
					if ctx.Err() != nil {
						t.Fatalf("authorized final entry canceled by shutdown: %v", ctx.Err())
					}
					if path == "refused" {
						return &executor.ProgressReportError{Outcome: executor.ProgressReportRefused, Err: cause}
					}
					if path == "unknown" {
						return cause
					}
					return nil
				}
				f.backend.after = func(string) {
					if prepared == nil || prepared.handle.delivery != prepared || !prepared.deadline.Equal(deadline) {
						t.Fatal("report replaced the final notification window")
					}
				}
				err := f.loop(true, source).runTask(ctx, f.lease)
				if entries != 1 {
					t.Fatalf("final entries=%d want=1", entries)
				}
				wantProgress := 1
				if path == "initial" || path == "refused" || path == "unknown" {
					wantProgress = 0
				}
				if finalProgress != wantProgress {
					t.Fatalf("final progress count=%d want=%d", finalProgress, wantProgress)
				}
				if path == "refused" || path == "unknown" || strings.HasPrefix(path, "progress_") {
					assertHandled(t, err)
					if !errors.Is(err, cause) || len(f.backend.reasons) != 1 || !strings.HasPrefix(f.backend.reasons[0], "PROGRESS_REPORT_") {
						t.Fatalf("notification fallback lost cause or reason: err=%v reasons=%v", err, f.backend.reasons)
					}
					f.trace.wantReports(t, "fail")
					f.trace.before(t, "enter:checked", "fail")
					if finalProgress > 0 {
						f.trace.before(t, "enter:checked", "final-progress")
						f.trace.before(t, "final-progress", "fail")
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					f.trace.wantReports(t, "complete")
					f.trace.before(t, "enter:checked", "complete")
					if finalProgress > 0 {
						f.trace.before(t, "enter:checked", "final-progress")
						f.trace.before(t, "final-progress", "complete")
					}
				}
				f.evidence(t, false, false)
			})
		}
	})
	t.Run("frozen_escalation", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		h := newLeaseHandle(parent, executor.LeaseBinding{TaskID: f.lease.TaskID, ExecutionID: "notification-baseline", Lease: executor.LeaseRef{Token: f.lease.LeaseToken, Generation: f.lease.LeaseGeneration}}, nil, nil)
		defer h.Retire()
		runner := f.runner(true, nil)
		event := executor.EscalationEvent{
			TaskID: f.lease.TaskID, Reason: executor.EscalationReasonHumanReviewRequest,
			TaskSpec: []byte(`{"input":1}`), Options: []string{"continue", "stop"}, Metadata: map[string]string{"state": "review"},
			Dehydration: &executor.DehydrationPayload{WorkspacePatch: []byte("original patch"), EngineMetadata: map[string]string{"model": "original"}},
		}
		want := executor.EscalationEvent{
			TaskID: f.lease.TaskID, Reason: executor.EscalationReasonHumanReviewRequest,
			TaskSpec: []byte(`{"input":1}`), Options: []string{"continue", "stop"}, Metadata: map[string]string{"state": "review"},
			Dehydration: &executor.DehydrationPayload{WorkspacePatch: []byte("original patch"), EngineMetadata: map[string]string{"model": "original"}},
		}
		want.Question = "Engine requests human review. The engine requested guidance. How should work proceed?"
		want.Metadata["decision_title"] = "Engine requests human review"
		want.Metadata["decision_description"] = "The engine requested guidance."
		want.Metadata["reason"] = want.Reason
		entry := &executor.TerminalEntry{From: "working", State: "review"}
		progress := &executor.TerminalProgress{Percentage: 90, Message: "review"}
		runner.reporter = guardTaskSource(f.backend, h)
		runner.finalizer = runner.newFinalizer(context.WithValue(h.Context(), leaseHandleKey{}, h), f.lease)
		request := executor.Finalization{Payload: executor.TerminalPayload{Kind: executor.TerminalReportEscalate, Event: event}, Entry: entry, Progress: progress}
		ctx, err := runner.finalizer.Prepare(context.WithValue(h.Context(), leaseHandleKey{}, h), request)
		if err != nil {
			t.Fatal(err)
		}
		first := h.delivery
		deadline, _ := ctx.Deadline()
		event.TaskSpec[9] = '2'
		event.Options[0] = "changed"
		event.Metadata["state"] = "changed"
		event.Dehydration.WorkspacePatch[0] = 'x'
		event.Dehydration.EngineMetadata["model"] = "changed"
		entry.State = "changed"
		progress.Message = "changed"
		cancel()
		source := runner.reporter
		if err := source.(executor.WorkflowStateReporter).EnterWorkflowState(ctx, f.lease.LeaseToken, "working", "review"); err != nil {
			t.Fatal(err)
		}
		if err := source.Progress(ctx, f.lease.LeaseToken, 90, "review"); err != nil {
			t.Fatal(err)
		}
		if err := runner.finalizer.Finalize(ctx, request); err != nil {
			t.Fatal(err)
		}
		f.trace.wantReports(t, "escalate")
		if len(f.backend.events) != 1 || !reflect.DeepEqual(f.backend.events[0], want) {
			t.Fatalf("prepared escalation was not frozen: got=%+v want=%+v", f.backend.events, want)
		}
		if h.delivery != first || h.delivery.Context().Err() != nil {
			t.Fatal("report replaced preparation or used canceled parent")
		}
		if got, _ := ctx.Deadline(); !got.Equal(deadline) {
			t.Fatalf("report refreshed deadline: got=%v want=%v", got, deadline)
		}
	})
}
