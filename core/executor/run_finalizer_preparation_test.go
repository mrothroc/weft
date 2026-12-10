package executor

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestWorkflowFinalizerPreparedNotifications(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportComplete, TerminalReportFail, TerminalReportEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			original := Finalization{Payload: TerminalPayload{Kind: kind, Reason: "selected", Result: RunResult{Artifacts: []string{"original"}}, Event: EscalationEvent{Options: []string{"original"}, Metadata: map[string]string{"note": "original"}, TaskSpec: []byte(`{"a":1}`), Dehydration: &DehydrationPayload{WorkspacePatch: []byte("original"), GateHistory: []GateAttempt{{AttemptNumber: 2}}, EngineMetadata: map[string]string{"engine": "original"}}}}, Entry: &TerminalEntry{From: "work", State: "done"}, Progress: &TerminalProgress{Percentage: 100, Message: "original"}, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}}
			// Independent expected bytes and pointers discriminate mutation at admission.
			expected := Finalization{Payload: TerminalPayload{Kind: kind, Reason: "selected", Result: RunResult{Artifacts: []string{"original"}}, Event: EscalationEvent{Options: []string{"original"}, Metadata: map[string]string{"note": "original"}, TaskSpec: []byte(`{"a":1}`), Dehydration: &DehydrationPayload{WorkspacePatch: []byte("original"), GateHistory: []GateAttempt{{AttemptNumber: 2}}, EngineMetadata: map[string]string{"engine": "original"}}}}, Entry: &TerminalEntry{From: "work", State: "done"}, Progress: &TerminalProgress{Percentage: 100, Message: "original"}, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}}
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Second))
			defer cancel()
			prepares, publishes, stops, calls := 0, 0, 0, 0
			var preparedDeadline time.Time
			source := &MockTaskSource{CompleteFn: func(_ context.Context, _ string, r RunResult) error {
				calls++
				if !reflect.DeepEqual(r, expected.Payload.Result) {
					t.Error("prepared payload changed after admission")
				}
				return nil
			}, FailFn: func(_ context.Context, _, reason string) error {
				calls++
				if reason != expected.Payload.Reason {
					t.Error("prepared payload changed after admission")
				}
				return nil
			}, EscalateFn: func(_ context.Context, _ string, e EscalationEvent) error {
				calls++
				if !reflect.DeepEqual(e, expected.Payload.Event) {
					t.Error("prepared payload changed after admission")
				}
				return nil
			}}
			admission := terminalAdmissionFunc(func(ctx context.Context, out PreparedOutcome, deadline time.Time) (TerminalDelivery, error) {
				prepares++
				preparedDeadline = deadline
				if len(out.Reports) != 1 || !reflect.DeepEqual(out.Reports[0], expected.Payload) || !reflect.DeepEqual(out.Entry, expected.Entry) || !reflect.DeepEqual(out.Progress, expected.Progress) {
					t.Error("prepared payload changed before admission")
				}
				original.Payload.Result.Artifacts[0] = "changed"
				original.Payload.Event.Options[0] = "changed"
				original.Payload.Event.Metadata["note"] = "changed"
				original.Payload.Event.TaskSpec[5] = '2'
				original.Payload.Event.Dehydration.WorkspacePatch[0] = 'X'
				original.Payload.Event.Dehydration.GateHistory[0].AttemptNumber = 9
				original.Payload.Event.Dehydration.EngineMetadata["engine"] = "changed"
				original.Entry.State = "changed"
				original.Progress.Message = "changed"
				deliveryCtx, release := context.WithDeadline(context.WithoutCancel(ctx), deadline)
				t.Cleanup(release)
				return &finalizerTestDelivery{ctx: deliveryCtx, publish: func(error) { publishes++ }}, nil
			})
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: TaskLease{TaskID: "task", LeaseToken: "token"}, Source: source, Admission: admission})
			f.SetOutputStop(func() { stops++ })
			prepared, err := f.Prepare(ctx, original)
			if err != nil {
				t.Fatal(err)
			}
			again, err := f.Prepare(ctx, expected)
			if err != nil || again != prepared {
				t.Fatalf("terminal readiness repeated: %v", err)
			}
			if _, err := f.Prepare(ctx, Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: "different"}}); err == nil {
				t.Fatal("prepared selection replaced")
			}
			cancel()
			if err := f.Finalize(prepared, original); err != nil {
				t.Fatal(err)
			}
			if prepares != 1 || publishes != 1 || stops != 1 || calls != 1 {
				t.Fatalf("terminal readiness repeated: prepares=%d publishes=%d stops=%d reports=%d", prepares, publishes, stops, calls)
			}
			deadline, _ := prepared.Deadline()
			if !deadline.Equal(preparedDeadline) {
				t.Fatal("terminal window deadline refreshed")
			}
			if receipt := f.Receipt(); !receipt.Attempted || !receipt.Confirmed || receipt.Kind != kind {
				t.Fatalf("prepared receipt=%+v", receipt)
			}
		})
	}
}

func TestRunFinalizerUnreportedHandoff(t *testing.T) {
	f := newRunnerContractFixture(t)
	cause := errors.New("ordinary error for caller")
	finalizer := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: f.lease, Source: f.source, Provisioner: f.prov, Checkpoints: f.store})
	ws, err := f.prov.Provision(context.Background(), ProvisionOptsFromLease(f.lease))
	if err != nil {
		t.Fatal(err)
	}
	finalizer.SetWorkspace(ws)
	if err := finalizer.FinishRun(context.Background(), cause); !errors.Is(err, cause) {
		t.Fatal(err)
	}
	f.trace.wantReports(t)
	f.evidence(t, true, true)
	if err := finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: "ordinary"}}); err != nil {
		t.Fatal(err)
	}
	f.trace.wantReports(t, "fail")
	f.evidence(t, false, false)
}

func TestRunFinalizerUnreportedDispositionFailureStopsFallback(t *testing.T) {
	f := newRunnerContractFixture(t)
	cause := errors.New("handoff disposition refused")
	provider := &finalizerDispositionProvisioner{runnerContractProvisioner: f.prov, err: cause}
	finalizer := NewRunFinalizer(context.Background(), RunFinalizerConfig{Lease: f.lease, Source: f.source, Provisioner: provider, Checkpoints: f.store})
	ws, err := provider.Provision(context.Background(), ProvisionOptsFromLease(f.lease))
	if err != nil {
		t.Fatal(err)
	}
	finalizer.SetWorkspace(ws)
	original := errors.New("ordinary workflow error")
	result := finalizer.HoldUnreported(context.Background(), original)
	var recovery *GateEvaluationRecoveryError
	if !errors.As(result, &recovery) || !errors.Is(result, cause) || !errors.Is(result, original) {
		t.Fatalf("unreported recovery lost cause: %v", result)
	}
	result = finalizer.Finalize(context.Background(), Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: "fallback"}})
	if !errors.As(result, &recovery) {
		t.Fatalf("recovery handoff permitted fallback: %v", result)
	}
	f.trace.wantReports(t)
	f.evidence(t, true, true)
}
