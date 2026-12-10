package executor

import (
	"context"
	"errors"
	"testing"
	"time"
)

type eventMetricSpy struct {
	calls, reads int
	got          GateMetrics
	task, name   string
	aggregate    *AggregatedMetrics
	err          error
	binding      LeaseBinding
}

func (m *eventMetricSpy) RecordGateResult(ctx context.Context, task, name string, result GateMetrics) error {
	m.calls++
	m.got = result
	m.task = task
	m.name = name
	m.binding, _ = LeaseBindingFromContext(ctx)
	return m.err
}
func (m *eventMetricSpy) Aggregate(context.Context) (*AggregatedMetrics, error) {
	m.reads++
	return m.aggregate, m.err
}
func TestSinkMetricsCollectorForwarding(t *testing.T) {
	ref := LeaseRef{Token: "private-metric-bearer", Generation: "epoch"}
	binding := LeaseBinding{Run: RunBinding{RunID: "metric-run", Attempt: 3, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}, Lease: ref, TaskID: "association"}
	collector := &eventMetricSpy{aggregate: &AggregatedMetrics{TotalEvaluations: 9}}
	s, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{Metrics: collector}), 11)
	if err != nil {
		t.Fatal(err)
	}
	projection := NewSinkMetricsCollector(s, collector)
	value := GateMetrics{Score: .8, AttemptNumber: 2, Duration: time.Second, Disposition: "APPROVED"}
	if err := projection.RecordGateResult(t.Context(), "association", "opaque-gate", value); err != nil {
		t.Fatal(err)
	}
	if collector.calls != 1 || collector.got != value || !collector.binding.Equal(binding) || collector.task != "association" || collector.name != "opaque-gate" {
		t.Fatalf("metric forwarding changed payload/context: %+v", collector)
	}
	aggregate, err := projection.Aggregate(t.Context())
	if err != nil || aggregate != collector.aggregate || collector.reads != 1 {
		t.Fatal("Aggregate did not delegate read")
	}
	_, events := s.Observation()
	if len(events) != 1 || events[0].Event.Kind != "gate_metrics" || events[0].Event.Durability != "best-effort" || events[0].Sequence != 11 {
		t.Fatalf("unexpected metric envelope/read append: %+v", events)
	}
	missing, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{}), 12)
	if err != nil {
		t.Fatal(err)
	}
	absent := NewSinkMetricsCollector(missing, nil)
	if err := absent.RecordGateResult(t.Context(), "", "opaque", value); err != nil {
		t.Fatal(err)
	}
	if _, err := absent.Aggregate(t.Context()); err == nil {
		t.Fatal("missing aggregate fabricated success")
	}
	_, local := missing.Observation()
	if local[0].Guarantee != "local-observation-only" {
		t.Fatal("absent collector fabricated persistence")
	}
	collector.err = errors.New("read error")
	if _, err := projection.Aggregate(t.Context()); err != collector.err {
		t.Fatal("Aggregate changed error")
	}
}
