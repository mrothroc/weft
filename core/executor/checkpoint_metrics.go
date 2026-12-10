package executor

import "sync/atomic"

// CheckpointMetrics holds atomic counters for checkpoint operations.
// These are process-global metrics: all workers share the same counters
// within a single process. Thread-safe for concurrent use.
type CheckpointMetrics struct {
	PruneExpiredTotal atomic.Int64
	PruneCorruptTotal atomic.Int64
	SaveTotal         atomic.Int64
	DeleteTotal       atomic.Int64
	ResumeOK          atomic.Int64
	ResumeFail        atomic.Int64
}

// Snapshot returns a point-in-time copy of the counters.
type CheckpointMetricsSnapshot struct {
	PruneExpiredTotal int64 `json:"checkpoint_prune_expired_total"`
	PruneCorruptTotal int64 `json:"checkpoint_prune_corrupt_total"`
	SaveTotal         int64 `json:"checkpoint_save_total"`
	DeleteTotal       int64 `json:"checkpoint_delete_total"`
	ResumeOK          int64 `json:"resume_success_total"`
	ResumeFail        int64 `json:"resume_fail_total"`
}

// Snapshot returns the current counter values.
func (m *CheckpointMetrics) Snapshot() CheckpointMetricsSnapshot {
	return CheckpointMetricsSnapshot{
		PruneExpiredTotal: m.PruneExpiredTotal.Load(),
		PruneCorruptTotal: m.PruneCorruptTotal.Load(),
		SaveTotal:         m.SaveTotal.Load(),
		DeleteTotal:       m.DeleteTotal.Load(),
		ResumeOK:          m.ResumeOK.Load(),
		ResumeFail:        m.ResumeFail.Load(),
	}
}

// GlobalCheckpointMetrics is the process-global checkpoint metrics instance.
var GlobalCheckpointMetrics = &CheckpointMetrics{}
