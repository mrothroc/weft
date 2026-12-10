package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestTerminalDiagnosticProjection(t *testing.T) {
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportFail, executor.TerminalReportEscalate} {
		for _, arm := range []string{"accepted", "missing-capability", "foreign-binding", "foreign-capability", "wrong-token", "wrong-kind", "stale-index", "in-flight", "failed", "changed-reason", "changed-task-spec", "changed-event-diagnostic"} {
			if kind == executor.TerminalReportFail && (arm == "changed-event-diagnostic" || arm == "changed-task-spec") {
				continue
			}
			t.Run(string(kind)+"/"+arm, func(t *testing.T) {
				diagnostic := &executor.FailureDiagnostic{Reason: "fixture", Message: "trusted"}
				payload := executor.TerminalPayload{Kind: kind, Reason: "fixture", Diagnostic: diagnostic}
				if kind == executor.TerminalReportEscalate {
					payload.Reason = ""
					payload.Event = executor.EscalationEvent{Reason: "fixture", Diagnostic: &executor.FailureDiagnostic{Reason: "fixture", Message: "trusted"}}
				}
				h, d, _ := preparedTestHandle(t, []executor.TerminalPayload{payload})
				diagnostic.Message = "mutated after admission"
				if h.delivery.outcome.Reports[0].Diagnostic.Message != "trusted" {
					t.Fatal("admission borrowed diagnostic")
				}
				var calls atomic.Int32
				source := guardTaskSource(&capabilitySource{calls: &calls}, h)
				ctx, token := d.Context(), h.Binding().Lease.Token
				switch arm {
				case "missing-capability":
					ctx = context.Background()
				case "foreign-binding":
					binding := h.Binding()
					binding.ExecutionID = "foreign"
					ctx = executor.WithLeaseBinding(ctx, binding)
				case "foreign-capability":
					ctx = context.WithValue(ctx, deliveryCapabilityKey{}, &preparedDelivery{})
				case "wrong-token":
					token = "foreign"
				case "stale-index":
					h.delivery.index = len(h.delivery.outcome.Reports)
				case "in-flight":
					h.delivery.reportInFlight = true
				case "failed":
					h.delivery.failed = true
				case "changed-task-spec":
					payload.Event.TaskSpec = []byte(`{"changed":true}`)
				case "changed-reason":
					payload.Reason = "foreign"
					payload.Event.Reason = "foreign"
				case "changed-event-diagnostic":
					payload.Event.Diagnostic = &executor.FailureDiagnostic{Reason: "foreign"}
				}
				var err error
				if arm == "wrong-kind" {
					err = source.Complete(ctx, token, executor.RunResult{})
				} else if kind == executor.TerminalReportFail {
					err = source.Fail(ctx, token, payload.Reason)
				} else {
					err = source.Escalate(ctx, token, payload.Event)
				}
				if arm == "accepted" {
					if err != nil || calls.Load() != 1 {
						t.Fatalf("frozen diagnostic refused: calls=%d err=%v", calls.Load(), err)
					}
				} else if err == nil || calls.Load() != 0 {
					t.Fatalf("foreign physical request admitted: calls=%d err=%v", calls.Load(), err)
				}
			})
		}
	}
}

func TestTerminalDiagnosticNotificationAlternative(t *testing.T) {
	h, d, _ := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportEscalate}}, func(outcome *executor.PreparedOutcome) {
		outcome.NotificationFailure = &executor.TerminalNotificationFailure{ReasonPrefix: "fixture"}
	})
	// Supply a refused notification before selecting its admitted alternative.
	h.delivery.notificationErr = errors.New("notification refused")
	alternative := executor.TerminalPayload{Kind: executor.TerminalReportFail, Reason: "notification failed", Diagnostic: &executor.FailureDiagnostic{Reason: "fixture", Message: "selected alternative"}}
	if err := h.SelectTerminalNotificationFailure(d.Context(), alternative); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	if err := guardTaskSource(&capabilitySource{calls: &calls}, h).Fail(d.Context(), h.Binding().Lease.Token, alternative.Reason); err != nil || calls.Load() != 1 {
		t.Fatalf("selected diagnostic alternative refused: calls=%d err=%v", calls.Load(), err)
	}
}
