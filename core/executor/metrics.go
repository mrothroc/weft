package executor

import (
	"context"
	"sync"
	"time"
)

// GateMetrics captures the result of a single gate evaluation within the
// executor runtime. This is a higher-level view than gate.GateResult: it
// records execution-level data (score, disposition, timing, attempt) rather
// than individual violation types.
type GateMetrics struct {
	// FindingsCount is the number of findings reported by the gate.
	FindingsCount int

	// Score is the gate's quality score for this evaluation (0.0–1.0).
	Score float64

	// Disposition is the gate's verdict: "APPROVED" or "NEEDS_REVISION".
	Disposition string

	// Duration is the wall-clock time the gate took to evaluate.
	Duration time.Duration

	// AttemptNumber identifies which revision attempt this evaluation
	// belongs to. The first attempt is 1.
	AttemptNumber int
}

// AggregatedMetrics provides summary statistics over all recorded gate
// evaluations. These map to Gate Analysis metrics at the executor level.
type AggregatedMetrics struct {
	// TotalEvaluations is the count of all recorded gate results.
	TotalEvaluations int

	// ApprovalRate is the fraction of first-attempt evaluations that
	// received an APPROVED disposition (omega at the executor level).
	ApprovalRate float64

	// MeanScore is the arithmetic mean of Score across all evaluations.
	MeanScore float64

	// CoverageMatrix maps gate names to their mean score, indicating
	// the average quality signal strength per gate type (Gamma at the
	// executor level). Low values indicate gates that consistently
	// produce low scores.
	CoverageMatrix map[string]float64
}

// MetricsCollector receives gate execution metrics from the RunnerRuntime
// and provides aggregated summaries. Implementations must be safe for
// concurrent use.
type MetricsCollector interface {
	// RecordGateResult records the outcome of a single gate evaluation.
	// The context is checked for cancellation before recording.
	RecordGateResult(ctx context.Context, taskID string, gateName string, result GateMetrics) error

	// Aggregate computes summary statistics over all recorded results.
	// The context is checked for cancellation before computing.
	Aggregate(ctx context.Context) (*AggregatedMetrics, error)
}

// NoOpCollector is a MetricsCollector that discards all data. Use it in
// environments where metrics collection is not needed.
type NoOpCollector struct{}

// RecordGateResult is a no-op that always returns nil.
func (NoOpCollector) RecordGateResult(_ context.Context, _, _ string, _ GateMetrics) error {
	return nil
}

// Aggregate returns a zero-valued AggregatedMetrics with an empty
// CoverageMatrix.
func (NoOpCollector) Aggregate(_ context.Context) (*AggregatedMetrics, error) {
	return &AggregatedMetrics{
		CoverageMatrix: make(map[string]float64),
	}, nil
}

// maxRecords is the maximum number of gate evaluation records kept by the
// InMemoryCollector. When this limit is exceeded, the oldest records are
// dropped.
const maxRecords = 10000

// record is an internal type that stores one gate evaluation alongside its
// identifying context (task and gate name).
type record struct {
	taskID   string
	gateName string
	metrics  GateMetrics
}

// InMemoryCollector stores gate metrics in memory and computes aggregated
// statistics on demand. It is safe for concurrent use.
//
// This implementation is intended for testing and short-lived processes.
// For production use with persistence, implement MetricsCollector against
// a durable store.
type InMemoryCollector struct {
	mu      sync.Mutex
	records []record
}

// NewInMemoryCollector returns a ready-to-use InMemoryCollector.
func NewInMemoryCollector() *InMemoryCollector {
	return &InMemoryCollector{}
}

// RecordGateResult appends a gate evaluation result to the in-memory store.
// Returns an error if the context is already cancelled.
func (c *InMemoryCollector) RecordGateResult(ctx context.Context, taskID string, gateName string, result GateMetrics) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.records = append(c.records, record{
		taskID:   taskID,
		gateName: gateName,
		metrics:  result,
	})

	// Drop the oldest records when the buffer exceeds the limit.
	// Copy to a new slice so the old backing array can be GC'd.
	if len(c.records) > maxRecords {
		kept := make([]record, maxRecords)
		copy(kept, c.records[len(c.records)-maxRecords:])
		c.records = kept
	}

	return nil
}

// Aggregate computes summary statistics over all recorded results.
//
//   - TotalEvaluations: count of all records
//   - ApprovalRate: (first-attempt approvals) / (first-attempt evaluations)
//   - MeanScore: arithmetic mean of all Score values
//   - CoverageMatrix: per-gate-name mean score
//
// Returns an error if the context is already cancelled.
func (c *InMemoryCollector) Aggregate(ctx context.Context) (*AggregatedMetrics, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	agg := &AggregatedMetrics{
		CoverageMatrix: make(map[string]float64),
	}

	n := len(c.records)
	if n == 0 {
		return agg, nil
	}

	agg.TotalEvaluations = n

	// Accumulators for mean score.
	var scoreSum float64

	// Accumulators for approval rate (first-attempt only).
	var firstAttempts int
	var firstAttemptApprovals int

	// Per-gate accumulators for coverage matrix.
	type gateAcc struct {
		scoreSum float64
		count    int
	}
	gateAccs := make(map[string]*gateAcc)

	for _, r := range c.records {
		scoreSum += r.metrics.Score

		if r.metrics.AttemptNumber == 1 {
			firstAttempts++
			if r.metrics.Disposition == "APPROVED" {
				firstAttemptApprovals++
			}
		}

		acc, ok := gateAccs[r.gateName]
		if !ok {
			acc = &gateAcc{}
			gateAccs[r.gateName] = acc
		}
		acc.scoreSum += r.metrics.Score
		acc.count++
	}

	agg.MeanScore = scoreSum / float64(n)

	if firstAttempts > 0 {
		agg.ApprovalRate = float64(firstAttemptApprovals) / float64(firstAttempts)
	}

	for gate, acc := range gateAccs {
		agg.CoverageMatrix[gate] = acc.scoreSum / float64(acc.count)
	}

	return agg, nil
}

// Reset clears all recorded data so the collector can be reused.
func (c *InMemoryCollector) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = nil
}
