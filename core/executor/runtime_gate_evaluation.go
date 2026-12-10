package executor

import (
	"context"
	"slices"

	"wefthq.dev/weft/core/gate"
)

func (r *RunnerRuntime) recordGateVerdict(ctx context.Context, result *gate.RunResult, attempt int) error {
	// An empty roster evaluates no gates; its vacuous accept is not a verdict.
	if len(r.lease.Contract.GateNames) == 0 {
		return nil
	}
	record := r.gateEvaluationRecord(attempt)
	record.ApplyVerdict(result)
	record.Violations = slices.Clone(record.Violations)
	return PersistGateEvaluation(ctx, r.taskSource, record, nil)
}
