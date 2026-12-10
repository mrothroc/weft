package scheduler

import (
	"fmt"
	"log/slog"

	"wefthq.dev/weft/internal/executor"
)

// complexitySignalExtraKey is a reserved neutral Extra key populated by
// plugin hydrators that want to contribute provider-owned complexity signals.
const complexitySignalExtraKey = "weft.complexity_signal"

// RoutingRules controls the thresholds for mapping complexity scores to cost tiers.
// These are configurable in daemon.yaml under routing_rules.
type RoutingRules struct {
	HighComplexityThreshold   int `yaml:"high_complexity_threshold"`
	MediumComplexityThreshold int `yaml:"medium_complexity_threshold"`
}

// DefaultRoutingRules returns routing rules with sensible defaults.
func DefaultRoutingRules() RoutingRules {
	return RoutingRules{
		HighComplexityThreshold:   7,
		MediumComplexityThreshold: 4,
	}
}

// WorkRouter routes tasks to the appropriate executor cost tier based on
// complexity signals extracted from the hydrated quest.
type WorkRouter struct {
	rules RoutingRules
}

// NewWorkRouter creates a WorkRouter with the given routing rules.
func NewWorkRouter(rules RoutingRules) *WorkRouter {
	return &WorkRouter{rules: rules}
}

// Score computes a complexity score from the task's signals.
// The score is a weighted sum of:
//   - Priority: critical=3, high=2, medium=1, low=0
//   - Plugin-provided complexity signal
//   - Description length: 1 for 200+, 2 for 500+ chars
//   - AC complexity: 1 point per 2 verification steps (max 3)
func (w *WorkRouter) Score(quest *executor.Quest) int {
	score := 0

	// Priority signal.
	switch quest.Task.Priority {
	case "critical":
		score += 3
	case "high":
		score += 2
	case "medium":
		score += 1
	case "low":
		score += 0
	}

	if sig, ok := quest.Context.Extra[complexitySignalExtraKey].(int); ok {
		score += sig
	}

	// Description length signal.
	descLen := len(quest.Task.Description)
	if descLen >= 500 {
		score += 2
	} else if descLen >= 200 {
		score += 1
	}

	// Acceptance criteria / verification steps: 1 per 2 steps, max 3.
	verifyCount := len(quest.Verification)
	verifyScore := verifyCount / 2
	if verifyScore > 3 {
		verifyScore = 3
	}
	score += verifyScore

	return score
}

// TierForScore maps a complexity score to a cost tier string.
func (w *WorkRouter) TierForScore(score int) string {
	if score >= w.rules.HighComplexityThreshold {
		return "high"
	}
	if score >= w.rules.MediumComplexityThreshold {
		return "medium"
	}
	return "low"
}

// Route selects the best available executor for the given task based on its
// complexity score. It returns the executor name.
//
// Selection strategy:
//  1. Compute complexity score and target tier.
//  2. Find executors in the target tier with free capacity.
//  3. If none, fall back to adjacent tier (up before down to avoid quality degradation).
//  4. If still none, return error.
func (w *WorkRouter) Route(quest *executor.Quest, available []executor.ExecutorInfo) (string, error) {
	score := w.Score(quest)
	targetTier := w.TierForScore(score)

	slog.Debug("routing task",
		"task_id", quest.Task.ID,
		"complexity_score", score,
		"target_tier", targetTier,
	)

	// Filter to executors with free capacity.
	var withCapacity []executor.ExecutorInfo
	for _, ei := range available {
		if ei.ActiveSessions < ei.MaxConcurrent {
			withCapacity = append(withCapacity, ei)
		}
	}

	if len(withCapacity) == 0 {
		return "", fmt.Errorf("no executors with free capacity for task %s", quest.Task.ID)
	}

	// Try exact tier match.
	if name := firstInTier(withCapacity, targetTier); name != "" {
		slog.Info("routed task to executor",
			"task_id", quest.Task.ID,
			"complexity_score", score,
			"target_tier", targetTier,
			"executor", name,
			"fallback", false,
		)
		return name, nil
	}

	// Fallback: try adjacent tiers. Prefer up (higher quality) before down.
	tierOrder := fallbackOrder(targetTier)
	for _, tier := range tierOrder {
		if name := firstInTier(withCapacity, tier); name != "" {
			slog.Info("routed task to executor (fallback)",
				"task_id", quest.Task.ID,
				"complexity_score", score,
				"target_tier", targetTier,
				"fallback_tier", tier,
				"executor", name,
				"fallback", true,
			)
			return name, nil
		}
	}

	// Last resort: pick any available executor regardless of tier.
	name := withCapacity[0].Name
	slog.Warn("routed task to untiered executor",
		"task_id", quest.Task.ID,
		"complexity_score", score,
		"target_tier", targetTier,
		"executor", name,
	)
	return name, nil
}

// firstInTier returns the name of the first executor matching the given cost tier,
// or empty string if none match.
func firstInTier(executors []executor.ExecutorInfo, tier string) string {
	for _, ei := range executors {
		if ei.CostTier == tier {
			return ei.Name
		}
	}
	return ""
}

// fallbackOrder returns the tier search order for fallback, preferring
// up (higher quality) before down to avoid quality degradation.
func fallbackOrder(targetTier string) []string {
	switch targetTier {
	case "high":
		return []string{"medium", "low"}
	case "medium":
		return []string{"high", "low"}
	case "low":
		return []string{"medium", "high"}
	default:
		return []string{"high", "medium", "low"}
	}
}
