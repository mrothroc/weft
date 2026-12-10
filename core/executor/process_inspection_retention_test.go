package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestFinalizerFailInspectionRetention(t *testing.T) {
	for _, inspection := range []bool{false, true} {
		t.Run(fmt.Sprint(inspection), func(t *testing.T) {
			f := newRunnerContractFixture(t)
			p := runnerContractManagedProvisioner{f.prov}
			ws, err := p.Provision(t.Context(), ProvisionOptsFromLease(f.lease))
			if err != nil {
				t.Fatal(err)
			}
			finalizer := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: f.lease, Source: f.source, Provisioner: p, Checkpoints: f.store})
			finalizer.SetWorkspace(ws)
			// Decode the additive selection so the pre-change test compiles and proves
			// the semantic loss of retention, rather than a missing-field compile error.
			var request Finalization
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"Payload":{"Kind":"fail","Reason":"fixture"},"InspectionRequired":%t}`, inspection)), &request); err != nil {
				t.Fatal(err)
			}
			if err := finalizer.Finalize(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			trace := f.trace.snapshot()
			if finalizer.Receipt().Kind != TerminalReportFail || !finalizer.Receipt().Confirmed || f.store.deleteCount != 1 {
				t.Fatalf("receipt/clearance: %+v trace=%v", finalizer.Receipt(), trace)
			}
			if inspection {
				if slices.Contains(trace, "cleanup") || slices.Contains(trace, "disposition:"+WorktreeCleanupReady) || !slices.Contains(trace, "disposition:"+WorktreeInspectionOnly) {
					t.Fatalf("inspection Fail cleaned: %v", trace)
				}
			} else if !slices.Contains(trace, "cleanup") {
				t.Fatalf("ordinary Fail did not clean: %v", trace)
			}
		})
	}
}

func TestFinalizerDiagnosticNotificationAlternative(t *testing.T) {
	diagnostic := &FailureDiagnostic{Reason: "fixture", Message: "trusted explanation"}
	selections, reports := 0, 0
	admission := blockedNotificationAdmission{
		terminalAdmissionFunc: func(ctx context.Context, outcome PreparedOutcome, _ time.Time) (TerminalDelivery, error) {
			if outcome.Reports[0].Diagnostic == nil || *outcome.Reports[0].Diagnostic != *diagnostic {
				t.Fatal("initial admitted diagnostic missing")
			}
			return &finalizerTestDelivery{ctx: ctx, publish: func(error) {}}, nil
		},
		selectFailure: func(_ context.Context, payload TerminalPayload) error {
			selections++
			if payload.Kind != TerminalReportFail || payload.Diagnostic == nil || *payload.Diagnostic != *diagnostic {
				t.Fatalf("alternative lost diagnostic: %+v", payload)
			}
			return nil
		},
	}
	source := &MockTaskSource{FailFn: func(ctx context.Context, _, _ string) error {
		reports++
		cap := preparedRunEventFromContext(ctx)
		if cap == nil || cap.payload.Diagnostic == nil || *cap.payload.Diagnostic != *diagnostic {
			t.Fatal("alternative event capability lost diagnostic")
		}
		return nil
	}}
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: newTestLease(), Source: source, Admission: admission})
	request := Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate}, Diagnostic: diagnostic, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}}
	ctx, err := f.Prepare(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	cause := &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("fixture refused")}
	if err := f.SelectNotificationFailure(ctx, cause); err != nil {
		t.Fatal(err)
	}
	if err := f.Finalize(ctx, request); !errors.Is(err, cause) || selections != 1 || reports != 1 || !f.Receipt().Confirmed {
		t.Fatalf("alternative did not settle once: selections=%d reports=%d err=%v", selections, reports, err)
	}
}

func TestTerminalDiagnosticReceiptIntegrity(t *testing.T) {
	payload := terminalEventPayload{TerminalPayload: TerminalPayload{Kind: TerminalReportFail, Reason: "fixture", Diagnostic: &FailureDiagnostic{Reason: "fixture", Message: "trusted"}}}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	event := RunEvent{EventID: "fixture", Sequence: 1, Payload: raw}
	receipt := EventReceipt{EventID: "fixture", Sequence: 1, Accepted: true, Guarantee: "fixture", Event: &event}
	if err := ValidateEventReceipt(event, receipt); err != nil {
		t.Fatal(err)
	}
	forged := event
	payload.Diagnostic.Message = "forged"
	forged.Payload, _ = json.Marshal(payload)
	receipt.Event = &forged
	if err := ValidateEventReceipt(event, receipt); err == nil {
		t.Fatal("receipt changed diagnostic")
	}
}
