package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type outsidePublisher struct {
	published int
}

func (p *outsidePublisher) Prepare(_ context.Context, outcome, _ string, _ EscalationEvent) (OutsideDecisionSelection, error) {
	return OutsideDecisionSelection{OutcomeID: outcome, OutcomeKind: OutsideDecisionRequired, SourceBinding: json.RawMessage(`{"kind":"worker"}`), ProviderNamespace: "owner-fixture", EntityRef: "item-fixture", RequestDigest: strings.Repeat("a", 64), PayloadRef: "private-fixture"}, nil
}
func (p *outsidePublisher) Publish(_ context.Context, event RunEvent, s OutsideDecisionSelection) (OutsideDecisionConfirmation, error) {
	p.published++
	return OutsideDecisionConfirmation{OutcomeID: s.OutcomeID, SelectedEventID: event.EventID, SelectedRequestDigest: s.RequestDigest, ProviderNamespace: s.ProviderNamespace, DecisionID: "decision-fixture", PublicationReceiptID: "publication-fixture", PublicationReceiptDigest: strings.Repeat("b", 64), AcknowledgedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)}, nil
}

type outsideTestSink struct {
	events []RunEvent
	fail   bool
}

func (s *outsideTestSink) Deliver(_ context.Context, e RunEvent) (EventReceipt, error) {
	if s.fail {
		return EventReceipt{}, errors.New("selection refused")
	}
	s.events = append(s.events, e)
	return EventReceipt{EventID: e.EventID, Sequence: e.Sequence, Accepted: true, Guarantee: OutsideDecisionFactGuarantee, Event: &e}, nil
}
func TestOutsideDecisionFinalizer(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(map[bool]string{false: "confirmed", true: "selection-refused"}[refused], func(t *testing.T) {
			run := RunBinding{RunID: "run-fixture", Attempt: 1, DispatchedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC), Placement: "pool", Lease: LeaseRef{Token: "private-lease-fixture", Generation: "grant-fixture"}}
			binding := LeaseBinding{Run: run, Lease: run.Lease, TaskID: "item-fixture", ExecutionID: "execution-fixture"}
			sink := &outsideTestSink{fail: refused}
			session, err := NewRunEventSession(binding, sink, 7)
			if err != nil {
				t.Fatal(err)
			}
			publisher := &outsidePublisher{}
			ctx := WithLeaseBinding(t.Context(), binding)
			if err := DeliverOutsideDecision(ctx, session, publisher, EscalationEvent{}); err == nil {
				t.Fatal("unprepared caller selected an outcome")
			}
			source := &MockTaskSource{EscalateFn: func(ctx context.Context, _ string, event EscalationEvent) error {
				return DeliverOutsideDecision(ctx, session, publisher, event)
			}}
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: TaskLease{TaskID: binding.TaskID, Run: run, LeaseToken: run.Lease.Token, LeaseGeneration: run.Lease.Generation, ExecutionID: binding.ExecutionID}, Source: source})
			request := Finalization{Payload: TerminalPayload{Kind: TerminalReportEscalate, Event: EscalationEvent{TaskID: "item-fixture", Question: "Choose"}}}
			first := f.Finalize(ctx, request)
			second := f.Finalize(ctx, request)
			if (first == nil) != (!refused) || (second == nil) != (!refused) {
				t.Fatalf("finalizer results %v %v", first, second)
			}
			if refused {
				if publisher.published != 0 || len(sink.events) != 0 {
					t.Fatal("publication followed unauthorized selection")
				}
				return
			}
			if publisher.published != 1 || len(sink.events) != 2 || sink.events[0].Kind != OutsideDecisionSelected || sink.events[1].Kind != OutsideDecisionDeliveryConfirmed || sink.events[0].Sequence != 7 || sink.events[1].Sequence != 8 {
				t.Fatalf("one selected/confirmed sequence: %v", sink.events)
			}
		})
	}
}
