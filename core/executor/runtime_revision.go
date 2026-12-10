package executor

import (
	"encoding/json"
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
)

// RevisionContext carries gate findings from a rejected attempt back to
// the engine on the next execution pass. The engine can inspect these
// findings to focus its revision effort.
type RevisionContext struct {
	// Attempt is the 1-based revision attempt number.
	Attempt int `json:"attempt"`

	// Findings lists the violations from the most recent gate rejection.
	Findings []gate.Violation `json:"findings"`

	// PriorOutput is the StageOutput that was rejected, allowing the
	// engine to diff against it.
	PriorOutput *gate.StageOutput `json:"-"`
}

// injectRevisionInfo returns a TaskSpec containing gate findings from the
// prior attempt. Uses JSON injection for valid JSON specs, or a text preamble
// for augmented specs (text+JSON).
//
// This is a pure function — it does not touch RunnerRuntime state. The caller
// is responsible for snapshotting `spec` and `gateName` from r.lease.TaskSpec
// and r.lastGateName under r.mu, and for assigning the returned spec back
// under r.mu. Keeping the function pure eliminates the data race that occurred
// when the original receiver-method form read and wrote r.lease.TaskSpec
// outside of any lock.
//
// If findings is empty, spec is returned unchanged.
func injectRevisionInfo(attempt int, findings []gate.Violation, priorOutput *gate.StageOutput, spec json.RawMessage, gateName string) json.RawMessage {
	if len(findings) == 0 {
		return spec
	}

	// Try JSON injection first.
	var specMap map[string]any
	if err := json.Unmarshal(spec, &specMap); err == nil {
		if specMap == nil {
			specMap = make(map[string]any)
		}
		revision := RevisionSpecFields(attempt, gateName, findings, priorOutput)
		specMap["revision"] = revision
		if updated, err := json.Marshal(specMap); err == nil {
			return updated
		}
	}

	// Fallback: text preamble for augmented specs.
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n--- REVISION (attempt %d, gate: %s) ---\n", attempt, gateName)
	sb.WriteString("The previous attempt was rejected. Fix these issues:\n")
	for _, f := range findings {
		fmt.Fprintf(&sb, "- [%s] %s: %s\n", f.Severity, f.Type, f.Description)
	}
	sb.WriteString("---\n\n")
	return append([]byte(sb.String()), spec...)
}

// RevisionSpecFields is the common neutral revision envelope for both runners.
// Workflow-only instructions and artifact provenance extend this base record.
func RevisionSpecFields(attempt int, gateName string, findings []gate.Violation, priorOutput *gate.StageOutput) map[string]any {

	gateFindings := make([]map[string]any, 0, len(findings))
	for _, f := range findings {
		finding := map[string]any{
			"severity": f.Severity,
			"message":  f.Description,
		}
		if f.Type != "" {
			finding["category"] = f.Type
		}
		gateFindings = append(gateFindings, finding)
	}
	revision := map[string]any{
		"attempt":   attempt,
		"gate_name": gateName,
		"findings":  gateFindings,
	}
	if priorOutput != nil {
		summary := stageOutputString(priorOutput.Data)
		if len(summary) > 2000 {
			summary = summary[:2000] + "...(truncated)"
		}
		if summary != "" {
			revision["prior_output_summary"] = summary
		}
	}
	return revision
}
