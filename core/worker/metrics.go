package worker

import "sync/atomic"

// WorkerMetrics counts worker outcomes, including runs without checkpoint storage.
// Counters are process-global and safe for concurrent workers.
type WorkerMetrics struct{ TerminalReportRefusedTotal atomic.Int64 }

// WorkerMetricsSnapshot is a point-in-time copy of worker outcome counters.
type WorkerMetricsSnapshot struct {
	TerminalReportRefusedTotal int64 `json:"terminal_report_refused_total"`
}

func (m *WorkerMetrics) Snapshot() WorkerMetricsSnapshot {
	return WorkerMetricsSnapshot{TerminalReportRefusedTotal: m.TerminalReportRefusedTotal.Load()}
}

// GlobalWorkerMetrics is the process-global worker outcome metrics instance.
var GlobalWorkerMetrics = &WorkerMetrics{}
