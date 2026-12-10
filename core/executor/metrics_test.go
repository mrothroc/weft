package executor

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"
)

const floatTol = 1e-9

func almostEqual(a, b float64) bool {
	return math.Abs(a-b) < floatTol
}

// ---------- NoOpCollector ----------

func TestMetricsCollector_NoOp_RecordReturnsNil(t *testing.T) {
	var c NoOpCollector
	err := c.RecordGateResult(context.Background(), "task-1", "design-gate", GateMetrics{
		FindingsCount: 3,
		Score:         0.8,
		Disposition:   "APPROVED",
		Duration:      100 * time.Millisecond,
		AttemptNumber: 1,
	})
	if err != nil {
		t.Fatalf("expected nil error from NoOpCollector.RecordGateResult, got %v", err)
	}
}

func TestMetricsCollector_NoOp_AggregateReturnsZero(t *testing.T) {
	var c NoOpCollector
	agg, err := c.Aggregate(context.Background())
	if err != nil {
		t.Fatalf("expected nil error from NoOpCollector.Aggregate, got %v", err)
	}
	if agg == nil {
		t.Fatal("expected non-nil AggregatedMetrics from NoOpCollector.Aggregate")
	}
	if agg.TotalEvaluations != 0 {
		t.Errorf("expected TotalEvaluations=0, got %d", agg.TotalEvaluations)
	}
	if agg.ApprovalRate != 0 {
		t.Errorf("expected ApprovalRate=0, got %f", agg.ApprovalRate)
	}
	if agg.MeanScore != 0 {
		t.Errorf("expected MeanScore=0, got %f", agg.MeanScore)
	}
	if agg.CoverageMatrix == nil {
		t.Error("expected non-nil CoverageMatrix")
	}
	if len(agg.CoverageMatrix) != 0 {
		t.Errorf("expected empty CoverageMatrix, got %v", agg.CoverageMatrix)
	}
}

// ---------- InMemoryCollector: basic record and aggregate ----------

func TestMetricsCollector_InMemory_RecordAndAggregate(t *testing.T) {
	c := NewInMemoryCollector()

	_ = c.RecordGateResult(context.Background(), "task-1", "design-gate", GateMetrics{
		FindingsCount: 2,
		Score:         0.9,
		Disposition:   "APPROVED",
		Duration:      50 * time.Millisecond,
		AttemptNumber: 1,
	})
	_ = c.RecordGateResult(context.Background(), "task-1", "code-gate", GateMetrics{
		FindingsCount: 5,
		Score:         0.6,
		Disposition:   "NEEDS_REVISION",
		Duration:      200 * time.Millisecond,
		AttemptNumber: 1,
	})

	agg, err := c.Aggregate(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if agg.TotalEvaluations != 2 {
		t.Errorf("TotalEvaluations = %d, want 2", agg.TotalEvaluations)
	}
}

// ---------- InMemoryCollector: ApprovalRate ----------

func TestMetricsCollector_InMemory_ApprovalRate_FirstAttemptOnly(t *testing.T) {
	c := NewInMemoryCollector()

	// First attempt: approved
	_ = c.RecordGateResult(context.Background(), "task-1", "gate-a", GateMetrics{
		Score: 0.9, Disposition: "APPROVED", AttemptNumber: 1,
	})
	// First attempt: rejected
	_ = c.RecordGateResult(context.Background(), "task-2", "gate-a", GateMetrics{
		Score: 0.3, Disposition: "NEEDS_REVISION", AttemptNumber: 1,
	})
	// Second attempt (retry): approved — should NOT count toward approval rate
	_ = c.RecordGateResult(context.Background(), "task-2", "gate-a", GateMetrics{
		Score: 0.8, Disposition: "APPROVED", AttemptNumber: 2,
	})
	// First attempt: approved
	_ = c.RecordGateResult(context.Background(), "task-3", "gate-a", GateMetrics{
		Score: 0.95, Disposition: "APPROVED", AttemptNumber: 1,
	})

	agg, err := c.Aggregate(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// 3 first-attempts, 2 approved => rate = 2/3
	expected := 2.0 / 3.0
	if !almostEqual(agg.ApprovalRate, expected) {
		t.Errorf("ApprovalRate = %f, want %f", agg.ApprovalRate, expected)
	}
}

func TestMetricsCollector_InMemory_ApprovalRate_AllApproved(t *testing.T) {
	c := NewInMemoryCollector()
	for i := 0; i < 5; i++ {
		_ = c.RecordGateResult(context.Background(), "task", "gate", GateMetrics{
			Disposition: "APPROVED", AttemptNumber: 1,
		})
	}

	agg, _ := c.Aggregate(context.Background())
	if !almostEqual(agg.ApprovalRate, 1.0) {
		t.Errorf("ApprovalRate = %f, want 1.0", agg.ApprovalRate)
	}
}

func TestMetricsCollector_InMemory_ApprovalRate_NoneApproved(t *testing.T) {
	c := NewInMemoryCollector()
	for i := 0; i < 3; i++ {
		_ = c.RecordGateResult(context.Background(), "task", "gate", GateMetrics{
			Disposition: "NEEDS_REVISION", AttemptNumber: 1,
		})
	}

	agg, _ := c.Aggregate(context.Background())
	if !almostEqual(agg.ApprovalRate, 0.0) {
		t.Errorf("ApprovalRate = %f, want 0.0", agg.ApprovalRate)
	}
}

// ---------- InMemoryCollector: MeanScore ----------

func TestMetricsCollector_InMemory_MeanScore(t *testing.T) {
	c := NewInMemoryCollector()

	_ = c.RecordGateResult(context.Background(), "t1", "g", GateMetrics{Score: 0.8, AttemptNumber: 1})
	_ = c.RecordGateResult(context.Background(), "t2", "g", GateMetrics{Score: 0.6, AttemptNumber: 1})
	_ = c.RecordGateResult(context.Background(), "t3", "g", GateMetrics{Score: 1.0, AttemptNumber: 1})

	agg, _ := c.Aggregate(context.Background())
	expected := (0.8 + 0.6 + 1.0) / 3.0
	if !almostEqual(agg.MeanScore, expected) {
		t.Errorf("MeanScore = %f, want %f", agg.MeanScore, expected)
	}
}

// ---------- InMemoryCollector: CoverageMatrix ----------

func TestMetricsCollector_InMemory_CoverageMatrix(t *testing.T) {
	c := NewInMemoryCollector()

	// design-gate: scores 0.9, 0.7 => mean 0.8
	_ = c.RecordGateResult(context.Background(), "t1", "design-gate", GateMetrics{Score: 0.9, AttemptNumber: 1})
	_ = c.RecordGateResult(context.Background(), "t2", "design-gate", GateMetrics{Score: 0.7, AttemptNumber: 1})

	// code-gate: scores 0.5, 0.5, 0.8 => mean 0.6
	_ = c.RecordGateResult(context.Background(), "t1", "code-gate", GateMetrics{Score: 0.5, AttemptNumber: 1})
	_ = c.RecordGateResult(context.Background(), "t2", "code-gate", GateMetrics{Score: 0.5, AttemptNumber: 1})
	_ = c.RecordGateResult(context.Background(), "t3", "code-gate", GateMetrics{Score: 0.8, AttemptNumber: 1})

	agg, _ := c.Aggregate(context.Background())

	if !almostEqual(agg.CoverageMatrix["design-gate"], 0.8) {
		t.Errorf("CoverageMatrix[design-gate] = %f, want 0.8", agg.CoverageMatrix["design-gate"])
	}
	expectedCode := (0.5 + 0.5 + 0.8) / 3.0
	if !almostEqual(agg.CoverageMatrix["code-gate"], expectedCode) {
		t.Errorf("CoverageMatrix[code-gate] = %f, want %f", agg.CoverageMatrix["code-gate"], expectedCode)
	}
}

// ---------- InMemoryCollector: empty state ----------

func TestMetricsCollector_InMemory_EmptyAggregate(t *testing.T) {
	c := NewInMemoryCollector()
	agg, err := c.Aggregate(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if agg.TotalEvaluations != 0 {
		t.Errorf("TotalEvaluations = %d, want 0", agg.TotalEvaluations)
	}
	if agg.ApprovalRate != 0 {
		t.Errorf("ApprovalRate = %f, want 0", agg.ApprovalRate)
	}
	if agg.MeanScore != 0 {
		t.Errorf("MeanScore = %f, want 0", agg.MeanScore)
	}
	if len(agg.CoverageMatrix) != 0 {
		t.Errorf("CoverageMatrix should be empty, got %v", agg.CoverageMatrix)
	}
}

// ---------- InMemoryCollector: Reset ----------

func TestMetricsCollector_InMemory_Reset(t *testing.T) {
	c := NewInMemoryCollector()
	_ = c.RecordGateResult(context.Background(), "t1", "g", GateMetrics{
		Score: 0.9, Disposition: "APPROVED", AttemptNumber: 1,
	})

	c.Reset()

	agg, _ := c.Aggregate(context.Background())
	if agg.TotalEvaluations != 0 {
		t.Errorf("TotalEvaluations = %d after Reset, want 0", agg.TotalEvaluations)
	}
	if agg.MeanScore != 0 {
		t.Errorf("MeanScore = %f after Reset, want 0", agg.MeanScore)
	}
}

// ---------- InMemoryCollector: context cancellation ----------

func TestMetricsCollector_InMemory_CancelledContext(t *testing.T) {
	c := NewInMemoryCollector()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := c.RecordGateResult(ctx, "t1", "g", GateMetrics{Score: 0.5})
	if err == nil {
		t.Fatal("expected error for cancelled context, got nil")
	}

	_, err = c.Aggregate(ctx)
	if err == nil {
		t.Fatal("expected error for cancelled context on Aggregate, got nil")
	}
}

// ---------- InMemoryCollector: concurrent access ----------

func TestMetricsCollector_InMemory_ConcurrentAccess(t *testing.T) {
	c := NewInMemoryCollector()
	const goroutines = 50
	const recordsPerGoroutine = 20

	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func(id int) {
			defer wg.Done()
			for j := 0; j < recordsPerGoroutine; j++ {
				_ = c.RecordGateResult(context.Background(), "task", "gate", GateMetrics{
					Score:         0.5,
					Disposition:   "APPROVED",
					AttemptNumber: 1,
				})
			}
		}(i)
	}

	wg.Wait()

	agg, err := c.Aggregate(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	expected := goroutines * recordsPerGoroutine
	if agg.TotalEvaluations != expected {
		t.Errorf("TotalEvaluations = %d, want %d", agg.TotalEvaluations, expected)
	}
	if !almostEqual(agg.MeanScore, 0.5) {
		t.Errorf("MeanScore = %f, want 0.5", agg.MeanScore)
	}
}

// ---------- Interface satisfaction ----------

func TestMetricsCollector_InterfaceSatisfaction(t *testing.T) {
	// Compile-time verification that both types satisfy the interface.
	var _ MetricsCollector = (*NoOpCollector)(nil)
	var _ MetricsCollector = (*InMemoryCollector)(nil)
}
