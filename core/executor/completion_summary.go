package executor

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/core/gate"
)

const (
	// CompletionScopeCurrentRun limits counts to the current invocation, not lifetime history.
	CompletionScopeCurrentRun = "current_run"
	// CompletionScopeCheckpointResume identifies recovery without reconstructed counters.
	CompletionScopeCheckpointResume = "checkpoint_resume"
	// NoWorkspaceResult declares that completion has no workspace delivery.
	NoWorkspaceResult = "no_workspace_result"
	// ProviderReportedResult records completion reported by the placement provider.
	ProviderReportedResult = string(CompletionProviderReported)
)

// UnavailableGateSummary describes an acknowledged evaluation without a verdict.
// PolicyAction is the effective action, rather than the binding's policy token.
type UnavailableGateSummary struct {
	GateName            string                   `json:"gate_name"`
	FromState           string                   `json:"from_state"`
	ToState             string                   `json:"to_state"`
	Attempt             int                      `json:"attempt"`
	UnavailabilityClass gate.UnavailabilityClass `json:"unavailability_class"`
	UnavailableReason   string                   `json:"unavailable_reason"`
	PolicyAction        string                   `json:"policy_action"`
}

// CompletionSummary carries known completion facts separately from verdict metrics.
// Nil counts are unknown; non-nil zero counts are measured zeros. Workflow gate
// counts are acknowledged audit rows, whereas runtime counts are verdict rounds.
// Scope identifies the accounting boundary; an empty scope is the legacy runtime
// summary. Disposition is absent unless the producer has a verdict disposition.
type CompletionSummary struct {
	ResultAbsenceReason string                   `json:"result_absence_reason,omitempty"`
	UnavailableGates    []UnavailableGateSummary `json:"unavailable_gates,omitempty"`
	GateEvaluations     *int                     `json:"gate_evaluations,omitempty"`
	Revisions           *int                     `json:"revisions,omitempty"`
	Disposition         string                   `json:"disposition,omitempty"`
	Scope               string                   `json:"scope,omitempty"`
}

// FormatCompletionSummary renders the human-readable completion prose shared by
// every runner placement. The status word is a literal because core owns no
// domain vocabulary and may not import a domain plugin. It never promotes
// absent measurements into zeros: the explicit CompletionSummary carrier is
// authoritative, including fields deliberately left absent.
func FormatCompletionSummary(result RunResult) string {
	facts := result.Completion
	if facts == nil {
		// Older runtime producers identify their measured statistics by disposition.
		// Without that signal, only individually nonzero legacy counts are known.
		facts = &CompletionSummary{Disposition: strings.TrimSpace(result.Metrics.Disposition)}
		if facts.Disposition != "" || result.Metrics.GateEvaluations != 0 {
			facts.GateEvaluations = &result.Metrics.GateEvaluations
		}
		if facts.Disposition != "" || result.RevisionCount != 0 {
			facts.Revisions = &result.RevisionCount
		}
	}
	var parts []string
	if facts.GateEvaluations != nil {
		parts = append(parts, fmt.Sprintf("%d gate evaluations", *facts.GateEvaluations))
	}
	if facts.Revisions != nil {
		parts = append(parts, fmt.Sprintf("%d revisions", *facts.Revisions))
	}
	if disposition := strings.TrimSpace(facts.Disposition); disposition != "" {
		parts = append(parts, "disposition="+disposition)
	}
	summary := "completed"
	if len(parts) > 0 {
		summary += ": " + strings.Join(parts, ", ")
	}
	if facts.Scope == CompletionScopeCurrentRun || facts.Scope == CompletionScopeCheckpointResume {
		if facts.GateEvaluations == nil && facts.Revisions == nil {
			summary += " (this run; counts unavailable)"
		} else {
			summary += " (this run)"
		}
	}
	if ref := result.WorkspaceResultRef; ref != nil {
		summary += fmt.Sprintf("; workspace_result_ref repository_common_dir=%q branch=%s base_commit=%s head_commit=%s", ref.RepositoryCommonDir, ref.Branch, ref.BaseCommit, ref.HeadCommit)
	} else if facts.ResultAbsenceReason == NoWorkspaceResult {
		summary += "; result_absence_reason=" + NoWorkspaceResult
	}
	for _, fact := range facts.UnavailableGates {
		summary += fmt.Sprintf("; unavailable_gate gate_name=%q from_state=%q to_state=%q attempt=%d unavailability_class=%s unavailable_reason=%q policy_action=%s", fact.GateName, fact.FromState, fact.ToState, fact.Attempt, fact.UnavailabilityClass, fact.UnavailableReason, fact.PolicyAction)
	}
	return summary
}
