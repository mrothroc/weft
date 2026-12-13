package worker

import (
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/executor"
)

// injectResumeDecisions creates a copy of the lease with decision context
// added to the task spec. Mirrors injectRevisionIntoLease's two strategies:
// JSON injection (for valid JSON specs, so the spec stays valid JSON and the
// structured revision path is preserved on a later attempt) and a markdown
// text preamble (for augmented specs that have text prefixed to JSON, or any
// non-JSON spec). The engine receives the human's answer(s) alongside the
// original spec fields.
func injectResumeDecisions(lease *executor.TaskLease) *executor.TaskLease {
	if len(lease.ResumeDecisions) == 0 {
		return lease
	}

	augmented := *lease

	// Try JSON injection first (works for specs that are valid standalone JSON).
	// Injecting under a structured key keeps the spec valid JSON so the
	// json.Unmarshal check in injectRevisionIntoLease still takes the
	// structured path on a later revision rather than falling back to text.
	var spec map[string]any
	if err := json.Unmarshal(lease.TaskSpec, &spec); err == nil {
		decisions := make([]map[string]any, 0, len(lease.ResumeDecisions))
		for _, d := range lease.ResumeDecisions {
			decisions = append(decisions, map[string]any{
				"question": d.Question,
				"answer":   d.Answer,
			})
		}
		spec["resume_decisions"] = decisions
		if updated, marshalErr := json.Marshal(spec); marshalErr == nil {
			augmented.TaskSpec = updated
			return &augmented
		}
	}

	// Fallback: prepend a markdown preamble (for non-JSON or text+JSON specs).
	augmented.TaskSpec = append([]byte(buildResumeDecisionsPreamble(lease.ResumeDecisions)), lease.TaskSpec...)
	return &augmented
}

// buildResumeDecisionsPreamble renders the human-readable escalation-resolution
// header prepended to non-JSON task specs.
func buildResumeDecisionsPreamble(decisions []executor.ResumeDecision) string {
	var b strings.Builder
	b.WriteString("## Resolved Escalation Context\n\n")
	b.WriteString("The following decision(s) were made by a human to resolve a prior escalation.\n")
	b.WriteString("Incorporate these answers into your work.\n\n")
	for _, d := range decisions {
		fmt.Fprintf(&b, "**Question:** %s\n", d.Question)
		fmt.Fprintf(&b, "**Answer:** %s\n", d.Answer)
		b.WriteString("\n")
	}
	b.WriteString("---\n\n")
	return b.String()
}
