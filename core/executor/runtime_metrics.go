package executor

import (
	"context"
	"log/slog"
	"time"

	"wefthq.dev/weft/core/gate"
)

// ExecutionMetrics captures aggregate gate evaluation statistics.
type ExecutionMetrics struct {
	GateEvaluations int     `json:"gate_evaluations"`
	FindingsCount   int     `json:"findings_count"`
	FinalScore      float64 `json:"final_score"`
	Disposition     string  `json:"disposition"`
}

// ProviderMetrics captures token usage metadata reported by the model
// provider. The fields surface provider-reported counts verbatim and are
// neutral for any LLM-backed engine (Claude, Codex, OpenAI, etc.); they are
// not the same as the domain-shaped Usage struct extracted in an earlier refactor (which
// also carried a CostUSD field tying it to a billing domain).
//
// purity-allow:provider-telemetry-token-counts-not-cost-shape
type ProviderMetrics struct {
	Provider         string `json:"provider,omitempty"`
	Model            string `json:"model,omitempty"`
	PromptTokens     int    `json:"prompt_tokens,omitempty"`     // purity-allow:provider-telemetry
	CompletionTokens int    `json:"completion_tokens,omitempty"` // purity-allow:provider-telemetry
	TotalTokens      int    `json:"total_tokens,omitempty"`
}

// recordGateMetrics sends per-gate results to the MetricsCollector.
func (r *RunnerRuntime) recordGateMetrics(ctx context.Context, result *gate.RunResult, attemptNumber int, duration time.Duration) {
	r.mu.RLock()
	m := r.metrics
	r.mu.RUnlock()
	if m == nil {
		return
	}

	for _, gr := range result.Results {
		if gr.IsNotApplicable() {
			continue
		}
		disp := "APPROVED"
		if !gr.Passed {
			disp = "NEEDS_REVISION"
		}
		if err := m.RecordGateResult(ctx, r.lease.TaskID, gr.GateName, GateMetrics{
			FindingsCount: len(gr.Violations),
			Disposition:   disp,
			Duration:      duration,
			AttemptNumber: attemptNumber,
		}); err != nil {
			slog.Warn("RecordGateResult failed", "task_id", r.lease.TaskID, "gate", gr.GateName, "error", err)
		}
	}

	// If no per-gate results but the run itself has a verdict, record it
	// as a single aggregate entry.
	if len(result.Results) == 0 {
		disp := "APPROVED"
		if !result.Accepted {
			disp = "NEEDS_REVISION"
		}
		if err := m.RecordGateResult(ctx, r.lease.TaskID, result.GateFamilyName, GateMetrics{
			FindingsCount: len(result.Violations),
			Disposition:   disp,
			Duration:      duration,
			AttemptNumber: attemptNumber,
		}); err != nil {
			slog.Warn("RecordGateResult failed", "task_id", r.lease.TaskID, "gate", result.GateFamilyName, "error", err)
		}
	}
}

// buildMetrics aggregates gate metrics from the full gate history.
func (r *RunnerRuntime) buildMetrics() ExecutionMetrics {
	r.mu.RLock()
	defer r.mu.RUnlock()

	m := ExecutionMetrics{
		GateEvaluations: len(r.gateHistory),
	}

	for _, gr := range r.gateHistory {
		m.FindingsCount += len(gr.Violations)
	}

	if len(r.gateHistory) > 0 {
		last := r.gateHistory[len(r.gateHistory)-1]
		if last.AllNotApplicable() {
			m.Disposition = GateEvaluationOutcomeNotApplicable
		} else if last.Accepted {
			m.Disposition = "APPROVED"
		} else {
			m.Disposition = "NEEDS_REVISION"
		}
	}

	return m
}
