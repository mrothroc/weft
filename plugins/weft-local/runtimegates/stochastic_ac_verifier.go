package runtimegates

import (
	"context"
	"fmt"
	"slices"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	acceptancegate "wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// stochasticACVerifierArtifact is the JSON payload sent through the
// configured review provider when verifying behavioral acceptance criteria.
// It is shaped like a WorkflowGateInput (Root, AcceptanceCriteria, TaskID,
// TaskTitle) plus the diff context the provider needs to reason about whether
// the diff plausibly implements the AC.
type stochasticACVerifierArtifact struct {
	Root               string   `json:"root"`
	TaskID             string   `json:"task_id,omitempty"`
	TaskTitle          string   `json:"task_title,omitempty"`
	AcceptanceCriteria string   `json:"acceptance_criteria"`
	DiffSummary        string   `json:"diff_summary"`
	TouchedPaths       []string `json:"touched_paths"`
}

// StochasticACVerifier is the production implementation of the
// stochastic AC verifier interface defined in the acceptance gate
// package. It dispatches the request through a process.GateRouter,
// reusing the active plugin transport rather than introducing a separate
// provider-specific path.
//
// The verifier is opt-in: it only runs when the workflow YAML's
// acceptance_check.stochastic stanza is non-empty AND the runner's
// signal-strength check decides the deterministic gate's verdict was
// weak. See plugins/weft-local/internal/gates/acceptance/stochastic.go
// for the cost-guard heuristic.
type StochasticACVerifier struct {
	router process.GateRouter
}

// NewStochasticACVerifier returns a verifier that dispatches through
// the given GateRouter. a missing router remains an observable unavailability when opted in.
func NewStochasticACVerifier(router process.GateRouter) *StochasticACVerifier {
	return &StochasticACVerifier{router: router}
}

// Verify implements acceptancegate.Verifier. It serializes the
// stochastic input as a JSON artifact and invokes the GateRouter under
// the gate name "acceptance_check". The cloud-side handler is expected
// to interpret the artifact's diff_summary + touched_paths + AC text
// and return APPROVED or NEEDS_REVISION with findings.
//
// On any router error we return the error to the caller; the gate
// runner propagates it so the workflow binding can apply its unavailable policy.
func (v *StochasticACVerifier) Verify(ctx context.Context, in acceptancegate.StochasticInput) ([]review.Finding, *acceptancegate.Usage, error) {
	if v == nil || v.router == nil {
		return nil, nil, &gate.EvaluationError{Reason: "provider_unavailable", Err: fmt.Errorf("stochastic AC verifier: nil router")}
	}
	if !v.router.HasReviewProvider() {
		return nil, nil, &gate.EvaluationError{Reason: "provider_unavailable", Err: fmt.Errorf("stochastic AC verifier: no review provider active")}
	}

	artifact := stochasticACVerifierArtifact{
		Root:               in.Root,
		TaskID:             in.TaskID,
		TaskTitle:          in.TaskTitle,
		AcceptanceCriteria: in.AcceptanceCriteria,
		DiffSummary:        in.DiffSummary,
		TouchedPaths:       append([]string(nil), in.TouchedPaths...),
	}

	cr, err := v.router.EvaluateGate(ctx, &process.GateRouteRequest{
		GateName: acceptanceCheckGateName,
		Artifact: artifact,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("stochastic AC verifier: dispatch: %w", err)
	}
	if cr == nil {
		return nil, nil, fmt.Errorf("stochastic AC verifier: nil result")
	}

	// The GateRouter contract returns the neutral
	// envelope; recover the rich SDLC review shape from Details. Review
	// providers are expected to populate Details on a successful evaluation, so
	// a decode failure here is an internal contract violation; surface it to
	// the caller rather than silently coercing to an empty ReviewResult.
	rr, err := review.FromCoreResult(*cr)
	if err != nil {
		return nil, nil, fmt.Errorf("stochastic AC verifier: decode coreresult: %w", err)
	}

	findings := slices.Clone(rr.Findings)
	for i := range findings {
		if err := normalizeProviderFinding(&findings[i]); err != nil {
			return nil, nil, fmt.Errorf("stochastic AC verifier: finding %d: %w", i+1, err)
		}
	}

	// If the provider explicitly returned NEEDS_REVISION but no findings,
	// synthesize one so the runner can flip disposition with a
	// human-readable message instead of silently approving.
	if rr.Disposition == review.DispositionNeedsRevision && len(findings) == 0 {
		summary := rr.EffectiveSummary()
		if summary == "" {
			summary = "stochastic AC verifier: behavioral acceptance criteria not satisfied by diff"
		}
		findings = append(findings, review.Finding{
			Severity:       "CRITICAL",
			Category:       "completion_evidence",
			Message:        summary,
			ActionClass:    workflow.ActionAutoFix,
			Recommendation: new(""),
		})
	}

	// Usage is best-effort: providers may attach usage to the
	// review.ReviewResult inside Details. A prior refactor collapsed the redundant Usage→Usage struct-rewrite to a pointer
	// pass-through after acceptance.Usage became a type alias for
	// review.Usage; the two types are now structurally identical so the
	// hand-rolled field copy was pure boilerplate. When the upstream
	// does not emit usage, rr.Usage is nil and we propagate nil to
	// preserve fail-open behavior.
	return findings, rr.Usage, nil
}

// normalizeProviderFinding canonicalizes the local projection of a delegated
// finding. Unknown classifications have no safe mapping to the retry policy.
func normalizeProviderFinding(finding *review.Finding) error {
	finding.Severity = review.NormalizeSeverity(finding.Severity)
	if _, known := review.SeverityCostOf(finding.Severity); !known {
		return fmt.Errorf("unknown severity %q", finding.Severity)
	}
	finding.ActionClass = review.NormalizeSeverity(finding.ActionClass)
	switch finding.ActionClass {
	case workflow.ActionMustFix, "REVISE":
		finding.ActionClass = workflow.ActionAutoFix
	case "", workflow.ActionAutoFix, workflow.ActionHumanDecision, workflow.ActionEscalate:
	default:
		return fmt.Errorf("unknown action class %q", finding.ActionClass)
	}
	switch finding.Source {
	case "", "artifact", "context":
	default:
		return fmt.Errorf("unknown source %q", finding.Source)
	}
	if finding.Recommendation == nil {
		finding.Recommendation = new("")
	}
	return nil
}
