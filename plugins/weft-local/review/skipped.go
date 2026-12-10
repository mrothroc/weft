package review

import (
	"fmt"
	"strings"
)

// GateSubcheckSkippedFinding creates a non-blocking INFO finding for skipped
// transient enrichment checks owned by weft-local review pipelines.
func GateSubcheckSkippedFinding(gateName, subcheck string, err error) Finding {
	label := gateUserLabel(gateName)
	subcheck = strings.TrimSpace(subcheck)
	if subcheck == "" {
		subcheck = "optional context lookup"
	}
	return Finding{
		Severity: "INFO",
		Category: "Subcheck Skipped",
		Message: fmt.Sprintf("%s skipped %s because %s.",
			label, subcheck, transientGateReason(err)),
		Recommendation: new(fmt.Sprintf("Retry %s in 30 seconds; if this persists, file a bug.",
			strings.ToLower(label))),
		Source:      "context",
		ActionClass: "HUMAN_DECISION",
	}
}

func gateUserLabel(toolName string) string {
	switch toolName {
	case "code.review", "code-review", "code_review":
		return "Code review"
	case "designs.review", "design-review", "design_review":
		return "Design review"
	case "releases.review", "plan-review", "plan_review":
		return "Plan review"
	default:
		if strings.TrimSpace(toolName) == "" {
			return "Gate"
		}
		return strings.ReplaceAll(toolName, "_", " ")
	}
}

func transientGateReason(err error) string {
	if err == nil {
		return "the subcheck was temporarily unavailable"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline"):
		return "the request timed out"
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "dial tcp"):
		return "the service was unreachable"
	case strings.Contains(msg, "eof"):
		return "the connection ended unexpectedly"
	default:
		return "a transient service error occurred"
	}
}
