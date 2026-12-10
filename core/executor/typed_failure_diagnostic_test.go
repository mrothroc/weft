package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestTypedFailureDiagnosticFrozen(t *testing.T) {
	for _, kind := range []TerminalReportKind{TerminalReportFail, TerminalReportEscalate} {
		t.Run(string(kind), func(t *testing.T) {
			diagnostic := &FailureDiagnostic{Reason: "ENGINE_FAILED", Message: strings.Repeat("界", 2000)}
			original := *diagnostic
			cause := errors.New("accepted typed cause")
			request := Finalization{Payload: TerminalPayload{Kind: kind, Reason: "unchanged physical reason", Event: EscalationEvent{Reason: "ENGINE_FAILED", Question: "original question"}}, Diagnostic: diagnostic, AcceptedResult: cause}
			var states, reports atomic.Int32
			source := &MockTaskSource{FailFn: func(_ context.Context, _, reason string) error {
				reports.Add(1)
				if reason != "unchanged physical reason" {
					t.Error(reason)
				}
				return nil
			}, EscalateFn: func(_ context.Context, _ string, event EscalationEvent) error {
				reports.Add(1)
				if event.Diagnostic == nil || event.Diagnostic.Reason != "ENGINE_FAILED" || !event.Diagnostic.MessageTruncated || len(event.Diagnostic.Message) > FailureMessageLimit {
					t.Errorf("typed projection lost: %+v", event.Diagnostic)
				}
				return nil
			}}
			f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: TaskLease{TaskID: "fixture", LeaseToken: "token"}, Source: source, PrepareState: func(_ context.Context, selected Finalization) error {
				states.Add(1)
				if selected.Diagnostic == nil || selected.Diagnostic.Reason != "ENGINE_FAILED" || !selected.Diagnostic.MessageTruncated {
					t.Errorf("typed state diagnostic lost: %+v", selected.Diagnostic)
				}
				selected.Diagnostic.Reason = "callback mutation"
				return nil
			}})
			if _, err := f.Prepare(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			diagnostic.Reason = "caller mutation"
			diagnostic.Message = "changed"
			again := request
			again.Diagnostic = &original
			if _, err := f.Prepare(t.Context(), again); err != nil {
				t.Fatal("original selection changed during projection", err)
			}
			if _, err := f.Prepare(t.Context(), request); err == nil {
				t.Fatal("different diagnostic admitted")
			}
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := f.Finalize(t.Context(), again); !errors.Is(err, cause) {
						t.Errorf("accepted cause lost: %v", err)
					}
				}()
			}
			wg.Wait()
			if states.Load() != 1 || reports.Load() != 1 {
				t.Fatal("duplicate preparation or terminal report", states.Load(), reports.Load())
			}
		})
	}
}
func TestTypedFailureDiagnosticRejectsConflictingProjection(t *testing.T) {
	f := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: TaskLease{TaskID: "fixture", LeaseToken: "token"}})
	_, err := f.Prepare(t.Context(), Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Diagnostic: &FailureDiagnostic{Reason: "foreign"}}}, Diagnostic: &FailureDiagnostic{Reason: "selected"}})
	if err == nil || !strings.Contains(err.Error(), "diagnostic differs") {
		t.Fatal(err)
	}
}

func TestTypedFailureDiagnosticLegacyProjection(t *testing.T) {
	payload := TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{Reason: "stable", Diagnostic: &FailureDiagnostic{Reason: "stable", Message: "detail", MessageTruncated: true}}}
	source := &legacyProjectionSource{}
	sink := NewLegacyEventSink(eventTestBinding(), LegacyEventPorts{Source: source})
	ctx := withPreparedRunEvent(t.Context(), payload, workspaceResultEvidence{})
	data, err := json.Marshal(terminalEventPayload{TerminalPayload: payload})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.deliverTerminal(ctx, RunEvent{Payload: data}); err != nil {
		t.Fatal(err)
	}
	if source.payload.Event.Diagnostic == nil || *source.payload.Event.Diagnostic != *payload.Event.Diagnostic {
		t.Fatal("typed legacy projection lost")
	}
	source.payload.Event.Diagnostic.Message = "receiver mutation"
	if payload.Event.Diagnostic.Message != "detail" {
		t.Fatal("receiver mutated frozen diagnostic")
	}
	forged := payload
	forged.Event.Diagnostic = &FailureDiagnostic{Reason: "stable", Message: "forged"}
	data, err = json.Marshal(terminalEventPayload{TerminalPayload: forged})
	if err != nil {
		t.Fatal(err)
	}
	if err := sink.deliverTerminal(ctx, RunEvent{Payload: data}); err == nil {
		t.Fatal("forged typed diagnostic admitted")
	}
}
