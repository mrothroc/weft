// Package observation declares how weft-local lifecycle gates participate in
// ADR 0028 report-only reconciliation.
//
// Declarations are metadata for the active storage owner's reconcile snapshot:
// an AI or execution gate is expensive and carries the command a caller can run
// explicitly, while a pure read-only gate is observe-only. Gates with neither a
// safe observer nor an expensive declaration remain unsupported rather than
// being guessed into observation.
package observation

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/core/reconcile"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
)

// Canonical weft-local gate names, as bound in the served workflows.
const (
	GatePlanReview           = "plan_review"
	GatePlanCompleteness     = "plan-completeness"
	GatePlanDesignCoverage   = "plan-design-coverage"
	GatePlanAdvisories       = "plan-advisories"
	GatePlanSeams            = "plan-seams"
	GateCodeReview           = "code_review"
	GateDesignReview         = "design_review"
	GateVerification         = "verification"
	GateAcceptanceCheck      = "acceptance_check"
	GateDocsCurrent          = "docs_current"
	GateStochasticEvidence   = "stochastic_evidence"
	GateReleaseShipped       = "release_shipped"
	GateEscalationResolution = "escalation_resolution_complete"
	GateDesignReviewClean    = "design_review_clean"
)

// Target supplies the concrete entity values substituted into a run remedy.
type Target struct {
	ProjectID string
	ReleaseID string
	TaskID    string
	Commit    string
	BaseRef   string
	Root      string
	Guidance  string
}

func (t Target) projectID() string { return valueOr(t.ProjectID, "<project-id>") }
func (t Target) releaseID() string { return valueOr(t.ReleaseID, "<release-id>") }
func (t Target) taskID() string    { return valueOr(t.TaskID, "<task-id>") }
func (t Target) root() string      { return valueOr(t.Root, "<absolute-root>") }
func (t Target) baseRef() string   { return valueOr(t.BaseRef, "<base-ref>") }
func (t Target) guidance() string {
	return valueOr(t.Guidance, "<what shipped and what to check>")
}

func valueOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// planReviewRemedy is the one command the release-plan gates share.
func planReviewRemedy(t Target) *coreresult.Remedy {
	return remedy.Agent(fmt.Sprintf("weft releases review --release-id %s", t.releaseID()))
}

// codeReviewRemedy is the release-scoped review command. The declared file
// roster is required for every non-task-scoped run.
func codeReviewRemedy(t Target) *coreresult.Remedy {
	return remedy.Agent(fmt.Sprintf(
		"weft code review --project-id %s --release-id %s --base-ref %s --root %s --code-files %s --guidance %s",
		t.projectID(), t.releaseID(), t.baseRef(), remedy.Quote(t.root()),
		remedy.Quote("<complete-related-files-json>"), remedy.Quote(t.guidance()),
	))
}

type declaration struct {
	gate   string
	mode   reconcile.Mode
	remedy func(Target) *coreresult.Remedy
}

// declarations is the single source of gate observation metadata. Expensive
// entries state the explicit run command; observe-only entries are pure reads.
var declarations = []declaration{
	{gate: GatePlanReview, mode: reconcile.Expensive, remedy: planReviewRemedy},
	{gate: GatePlanCompleteness, mode: reconcile.Expensive, remedy: planReviewRemedy},
	{gate: GatePlanDesignCoverage, mode: reconcile.Expensive, remedy: planReviewRemedy},
	{gate: GatePlanAdvisories, mode: reconcile.Expensive, remedy: planReviewRemedy},
	{gate: GatePlanSeams, mode: reconcile.Expensive, remedy: planReviewRemedy},
	{gate: GateCodeReview, mode: reconcile.Expensive, remedy: codeReviewRemedy},
	{gate: GateDesignReview, mode: reconcile.Expensive, remedy: func(t Target) *coreresult.Remedy {
		return remedy.Agent(fmt.Sprintf("weft designs review --task-id %s", t.taskID()))
	}},
	{gate: GateAcceptanceCheck, mode: reconcile.Expensive, remedy: func(t Target) *coreresult.Remedy {
		return remedy.Agent(fmt.Sprintf(
			"weft gate run acceptance_check --evidence %s",
			remedy.Quote(fmt.Sprintf(`{"root":%q,"task_id":%q}`, t.root(), t.taskID())),
		))
	}},
	{gate: GateVerification, mode: reconcile.Expensive, remedy: func(t Target) *coreresult.Remedy {
		return remedy.Agent(fmt.Sprintf(
			"weft gate run verification --evidence %s",
			remedy.Quote(fmt.Sprintf(`{"root":%q}`, t.root())),
		))
	}},
	{gate: GateDocsCurrent, mode: reconcile.Expensive, remedy: func(t Target) *coreresult.Remedy {
		return remedy.Agent(fmt.Sprintf(
			"weft gate run docs_current --evidence %s",
			remedy.Quote(fmt.Sprintf(`{"root":%q}`, t.root())),
		))
	}},
	{gate: GateStochasticEvidence, mode: reconcile.Expensive, remedy: func(Target) *coreresult.Remedy {
		return remedy.Agent(`weft gate run stochastic_evidence --evidence '{"evidence":"<evidence>"}'`)
	}},
	// Observe-only: these read recorded state without changing it.
	{gate: GateReleaseShipped, mode: reconcile.ObserveOnly},
	{gate: GateEscalationResolution, mode: reconcile.ObserveOnly},
	{gate: GateDesignReviewClean, mode: reconcile.ObserveOnly},
}

// Declarations builds declarations in binding order, leaving undeclared gates
// unsupported (absent from the snapshot bindings metadata).
func Declarations(gateNames []string, target Target) []reconcile.Declaration {
	out := make([]reconcile.Declaration, 0, len(gateNames))
	for _, name := range gateNames {
		for _, d := range declarations {
			if d.gate != name {
				continue
			}
			decl := reconcile.Declaration{Mode: d.mode}
			if d.mode == reconcile.Expensive && d.remedy != nil {
				if rem := d.remedy(target); rem.Valid() {
					decl.Remedy = rem
				}
			}
			decl.Gate = name
			out = append(out, decl)
			break
		}
	}
	return out
}

// UnknownCheckDiagnostic is the stable text for checks whose true state cannot
// be observed from local state. They are reported, never omitted or passed.
const UnknownCheckDiagnostic = "unknown, check manually"

// UnobservableItems returns the manual-check items for state weft-local cannot
// observe: CI verdicts on a commit and whether the release review fits the
// active provider's capacity. Each item is not_evaluated and carries a manual
// command; none is a pass.
func UnobservableItems(target Target) []reconcile.Item {
	commit := valueOr(target.Commit, "<commit-sha>")
	return []reconcile.Item{
		{
			Source:     "gate",
			Gate:       "ci_verdict",
			Kind:       "not_evaluated",
			Reason:     "unobservable",
			Diagnostic: UnknownCheckDiagnostic,
			Remedy:     remedy.Agent(fmt.Sprintf("gh api repos/<owner>/<repo>/commits/%s/check-runs", commit)),
		},
		{
			Source:     "gate",
			Gate:       "release_review_capacity",
			Kind:       "not_evaluated",
			Reason:     "unobservable",
			Diagnostic: UnknownCheckDiagnostic,
			Remedy: remedy.Agent(fmt.Sprintf(
				"git -C %s diff --stat %s...%s",
				remedy.Quote(target.root()), target.baseRef(), commit,
			)),
		},
		{
			Source:     "gate",
			Gate:       "release_review_scope",
			Kind:       "not_evaluated",
			Reason:     "unobservable",
			Diagnostic: UnknownCheckDiagnostic,
			Remedy:     codeReviewRemedy(target),
		},
	}
}
