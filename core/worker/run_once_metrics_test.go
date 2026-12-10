//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/executor"
)

type runMetricSpy struct {
	matchLoss bool
	calls     int
	err       error
	bound     bool
	values    []executor.GateMetrics
}

func (m *runMetricSpy) RecordGateResult(ctx context.Context, _, _ string, value executor.GateMetrics) error {
	m.calls++
	m.values = append(m.values, value)
	binding, ok := executor.LeaseBindingFromContext(ctx)
	m.bound = ok && binding.Run.RunID != ""
	if m.matchLoss {
		return &executor.LeaseLostError{Loss: executor.LeaseLoss{ExecutionID: binding.ExecutionID, TaskID: binding.TaskID, Lease: binding.Lease, Reason: executor.LeaseLossOwnerMismatch}}
	}
	return m.err
}
func (*runMetricSpy) Aggregate(context.Context) (*executor.AggregatedMetrics, error) {
	return &executor.AggregatedMetrics{TotalEvaluations: 7}, nil
}
func TestRunOnceMetricsThroughSink(t *testing.T) {
	for _, shape := range []string{"aggregate", "retry", "empty"} {
		t.Run(shape, func(t *testing.T) {
			collector := &runMetricSpy{}
			b, _, events, err := runOnceFlatFixture(t, shape, collector, "")
			want := 1
			if shape == "retry" {
				want = 2
			}
			wantAudits := want
			if shape == "empty" {
				wantAudits = 0
			}
			if err != nil || len(b.results) != 1 || collector.calls != want || want > 0 && !collector.bound {
				t.Fatalf("metrics projection not installed: err=%v calls=%d want=%d bound=%t", err, collector.calls, want, collector.bound)
			}
			audits, metrics := 0, 0
			lastAudit := -1
			for i, e := range events {
				if e.Kind == "gate_evaluation" {
					audits++
					lastAudit = i
				}
				if e.Kind == "gate_metrics" {
					metrics++
					if shape == "empty" {
						var payload struct {
							GateName string `json:"gate_name"`
						}
						if err := json.Unmarshal(e.Payload, &payload); err != nil {
							t.Fatal(err)
						}
						if e.Durability != "best-effort" || payload.GateName != "" {
							t.Fatal("empty-roster aggregate metric claimed an evaluated gate or required delivery")
						}
					} else if lastAudit < 0 || lastAudit >= i {
						t.Fatal("metric did not follow sink audit")
					}
				}
			}
			if audits != wantAudits || metrics != want {
				t.Fatalf("audit/metric counts=%d/%d want=%d/%d", audits, metrics, wantAudits, want)
			}
			if shape == "empty" && (len(b.records) != 0 || len(b.results[0].GateResults) != 0) {
				t.Fatal("empty roster claimed a gate evaluation")
			}
			if shape == "retry" {
				if b.results[0].RevisionCount != 1 || collector.values[0].AttemptNumber != 1 || collector.values[1].AttemptNumber != 2 {
					t.Fatal("metric projection changed revision attribution")
				}
			}
		})
	}
}
func TestRunOnceMetricsBestEffortFailure(t *testing.T) {
	for _, where := range []string{"sink", "collector", "lease-shaped-diagnostic"} {
		t.Run(where, func(t *testing.T) {
			collector := &runMetricSpy{}
			kind := ""
			switch where {
			case "sink":
				kind = "gate_metrics"
			case "collector":
				collector.err = errors.New("metrics unavailable")
			default:
				collector.matchLoss = true
			}
			b, observation, _, err := runOnceFlatFixture(t, "retry", collector, kind)
			if err != nil || len(b.results) != 1 || !observation.Terminal.Confirmed {
				t.Fatalf("best-effort metric failure changed outcome: %v results=%d observation=%+v", err, len(b.results), observation)
			}
			// Required preemption or orderly teardown can cancel independent
			// diagnostics. Pin the metric failures and receipts themselves.
			metrics := make(map[string]*executor.SinkDeliveryError)
			for _, err := range observation.Failures {
				var failure *executor.SinkDeliveryError
				if !errors.As(err, &failure) || failure.Durability != "best-effort" {
					t.Fatalf("unexpected non-diagnostic failure: %v", err)
				}
				if failure.Kind == "gate_metrics" {
					metrics[failure.EventID] = failure
				}
			}
			if len(metrics) != 2 {
				t.Fatalf("metric failures=%d want exactly two: %v", len(metrics), observation.Failures)
			}
			receipts := 0
			for _, receipt := range observation.Events {
				if receipt.Event == nil || receipt.Event.Kind != "gate_metrics" {
					continue
				}
				failure := metrics[receipt.EventID]
				if failure == nil || receipt.Accepted || receipt.Guarantee != "delivery-unconfirmed" {
					t.Fatalf("metric failure missing honest receipt: %+v", receipt)
				}
				switch where {
				case "sink":
					if failure.Error() != "diagnostic unavailable" {
						t.Fatalf("metric sink cause lost: %v", failure)
					}
				case "collector":
					if !errors.Is(failure, collector.err) {
						t.Fatalf("metric collector cause lost: %v", failure)
					}
				default:
					if !errors.Is(failure, executor.ErrLeaseLost) {
						t.Fatalf("lease-shaped diagnostic cause lost: %v", failure)
					}
				}
				receipts++
			}
			if receipts != 2 {
				t.Fatalf("metric failure receipts=%d want exactly two", receipts)
			}
			want := 2
			if where == "sink" {
				want = 0
			}
			if collector.calls != want {
				t.Fatalf("collector calls=%d want=%d", collector.calls, want)
			}
		})
	}
}

func TestRunOnceMetricsCapturedLoss(t *testing.T) {
	lease := executor.TaskLease{Run: fixtureRun("lost-metric-bearer", "epoch"), LeaseToken: "lost-metric-bearer", LeaseGeneration: "epoch"}
	_, h, err := captureRunExecution(t.Context(), &lease, nil, nil, false, func(context.Context, executor.LeaseLoss) {})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Retire()
	collector := &runMetricSpy{}
	projection := guardRunMetrics(collector, h)
	h.Lose(executor.LeaseLossOwnerMismatch, errors.New("actual loss"))
	if err := projection.RecordGateResult(t.Context(), "", "inspect", executor.GateMetrics{}); !errors.Is(err, executor.ErrLeaseLost) || collector.calls != 0 {
		t.Fatal("captured loss admitted a metric write")
	}
}
