package design

import (
	"context"
	"errors"
	"fmt"
	"strings"

	coregate "wefthq.dev/weft/core/gate"

	"wefthq.dev/weft/plugins/weft-local/internal/gates/kbconstraint"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// ConstraintCoverageDimension is the DesignDimensions name this gate judges.
const ConstraintCoverageDimension = "Constraint Coverage"

// KBConstraintGate checks that a design document addresses prior decisions
// from the knowledge base that are relevant to the task's domain. It checks
// references and leaves semantic agreement to independent review.
//
// This gate exists because code review cannot detect missing constraints —
// it reviews code quality, not whether the right code was written. The design
// stage is the only place where reference constraints (from prior decisions,
// existing implementations, or domain requirements) can be verified before
// implementation begins.
//
// The gate extracts domain terms from the design's problem_analysis section
// (which describes what the task is about), searches the KB for matching
// decisions, and checks if each decision's key concepts appear in the design.
// Unaddressed decisions produce MEDIUM findings in the "Constraint Coverage"
// category.
type KBConstraintGate struct {
	search kbconstraint.DecisionSearchFunc
	policy kbconstraint.KnowledgeResolutionPolicy
	// lastReason is the run-scoped coverage reason from the most recent Check.
	// Empty means the dimension was judged. ReasonNoKBDecisionsFound means this
	// run could not judge it. A clean evaluated run (decisions found, all
	// addressed) leaves it empty so the dimension stays in the ratio.
	//
	// The constructor starts with an unavailable reason so an unrun check
	// cannot receive credit (fd12fc07). Only a fully assessed result clears it.
	// This is mutable per-run state. The design review factory supplies a
	// fresh gate per run so concurrent reviews cannot share a coverage reason.
	lastReason string
}

// NewKBConstraintGate creates a gate backed by the given decision search
// function, injecting the default KnowledgeResolutionPolicy. A missing
// search dependency makes evaluation unavailable.
func NewKBConstraintGate(search kbconstraint.DecisionSearchFunc) *KBConstraintGate {
	return NewKBConstraintGateWithPolicy(search, kbconstraint.DefaultKnowledgeResolutionPolicy())
}

// NewKBConstraintGateWithPolicy creates a gate with an explicit
// KnowledgeResolutionPolicy. The policy is normalized so non-positive limits
// fall back to the defaults; Check reads every limit from the injected
// policy (no hardcoded caps).
func NewKBConstraintGateWithPolicy(search kbconstraint.DecisionSearchFunc, policy kbconstraint.KnowledgeResolutionPolicy) *KBConstraintGate {
	return &KBConstraintGate{
		search:     search,
		policy:     policy.Normalized(),
		lastReason: gate.ReasonKBSearchUnavailable,
	}
}

// Name returns the human-readable identifier for this gate.
func (g *KBConstraintGate) Name() string {
	return gate.KBConstraintCheckName
}

// DeclaredCategories always includes Constraint Coverage. Once this gate is
// in a run the dimension is not "no gate registered"; ReasonFor separates
// "could not search" from "searched and addressed".
func (g *KBConstraintGate) DeclaredCategories() []string {
	return []string{ConstraintCoverageDimension}
}

// ReasonFor reports the reason recorded by the most recent Check. Empty means
// the dimension was judged.
func (g *KBConstraintGate) ReasonFor(dimensionName string) string {
	if dimensionName != ConstraintCoverageDimension {
		return ""
	}
	return g.lastReason
}

// Check evaluates the design document against KB decisions.
func (g *KBConstraintGate) Check(ctx context.Context, input DesignInput) ([]gate.Finding, error) {
	g.lastReason = gate.ReasonKBSearchUnavailable
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g.search == nil {
		return nil, unavailableDecisionSearch(errors.New("run designs review in the serving plugin for a stored design"))
	}
	if strings.TrimSpace(input.ProjectID) == "" {
		return nil, errors.New("KB decision search requires a resolved task project")
	}

	// Extract domain terms from problem_analysis (describes the task's domain).
	// Also include proposed_solution for broader coverage.
	var searchText string
	if pa, ok := input.Document["problem_analysis"]; ok {
		searchText += kbconstraint.FlattenValue(pa) + " "
	}
	if ps, ok := input.Document["proposed_solution"]; ok {
		searchText += kbconstraint.FlattenValue(ps)
	}

	terms := g.policy.QueryTerms(searchText)
	if len(terms) == 0 {
		// The applicability check finished without enough domain context to query.
		g.lastReason = gate.ReasonNoSearchableDesignTerms
		return nil, nil
	}

	// Search KB for relevant decisions using each term.
	seen := make(map[string]bool)
	var relevant []kbconstraint.DecisionSummary
	for _, term := range terms {
		decisions, err := g.search(ctx, term, input.ProjectID, g.policy.DecisionsPerTermLimit)
		if err != nil {
			return nil, unavailableDecisionSearch(err)
		}
		for _, d := range decisions {
			if strings.TrimSpace(d.ID) == "" {
				g.lastReason = gate.ReasonKBDecisionUncheckable
				return nil, errors.New("decision search returned a hit with no identifier")
			}
			if !seen[d.ID] {
				seen[d.ID] = true
				relevant = append(relevant, d)
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(relevant) == 0 {
		// Searched and found nothing. Distinct from "found decisions and every
		// one was addressed", which leaves lastReason empty and stays evaluated.
		g.lastReason = gate.ReasonNoKBDecisionsFound
		return nil, nil
	}

	// Flatten the full design content for text matching.
	designText := strings.ToLower(kbconstraint.FlattenDocument(input.Document))

	// Check each relevant decision against the design content.
	var findings []gate.Finding
	for _, d := range relevant {
		referenced, checkable := kbconstraint.MatchDecisionReference(d.Title, designText)
		if !checkable {
			g.lastReason = gate.ReasonKBDecisionUncheckable
			return nil, fmt.Errorf("decision %q needs a title with significant terms", d.ID)
		}
		if referenced {
			continue
		}
		findings = append(findings, gate.Finding{
			Severity:       "MEDIUM",
			Category:       ConstraintCoverageDimension,
			Message:        fmt.Sprintf("KB decision %q (%s) may be relevant but is not addressed in the design", kbconstraint.TruncateStr(d.Title, 120), d.ID),
			Recommendation: new(fmt.Sprintf("Review this decision and address it in the design if applicable. Rationale: %s", kbconstraint.TruncateStr(d.Rationale, 120))),
			TaskID:         input.TaskID,
		})
	}

	g.lastReason = ""
	return findings, nil
}

func unavailableDecisionSearch(cause error) error {
	if errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
		return cause
	}
	return &coregate.EvaluationError{
		Reason: "provider_unavailable",
		Class:  coregate.UnavailabilityUnavailable,
		Err:    fmt.Errorf("KB decision search unavailable: %w", cause),
	}
}

// Compile-time assertion that KBConstraintGate implements gate.Gate[DesignInput].
var _ gate.Gate[DesignInput] = (*KBConstraintGate)(nil)
