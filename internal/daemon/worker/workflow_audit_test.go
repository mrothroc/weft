package worker

import (
	"context"
	"wefthq.dev/weft/core/executor"
)

// auditWfE2EBackend models the acknowledged recorder required by unavailable policy.
// Real durable persistence is covered by the closed-port CLI e2e.
type auditWfE2EBackend struct {
	*wfE2EBackend
	records []executor.GateEvaluationRecord
}

func (b *auditWfE2EBackend) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.records = append(b.records, record)
	return nil
}
