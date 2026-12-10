package design

import (
	"context"
	"fmt"
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// DesignReviewGateFactories returns the canonical ordered set of gate
// constructors for the local design-review pipeline. This is the single
// source of truth for which gates run; every design-review call site builds
// its pipeline from this list so adding or removing a gate is a one-line edit.
func DesignReviewGateFactories(search DecisionSearchFunc) []func() gate.Gate[DesignInput] {
	return []func() gate.Gate[DesignInput]{
		func() gate.Gate[DesignInput] { return NewStructuralGate() },
		func() gate.Gate[DesignInput] { return NewSecurityHeuristicGate() },
		func() gate.Gate[DesignInput] { return NewKBConstraintGate(search) },
	}
}

// NewDesignReviewPipeline runs rules without scoring or granting approval.
func NewDesignReviewPipeline(source string, search DecisionSearchFunc) *StructuralPipeline {
	return &StructuralPipeline{source: source, newGates: func() []gate.Gate[DesignInput] {
		factories := DesignReviewGateFactories(search)
		gates := make([]gate.Gate[DesignInput], 0, len(factories))
		for _, newGate := range factories {
			gates = append(gates, newGate())
		}
		return gates
	}}
}

// StructuralPipeline evaluates the declared rules; an incomplete run fails closed.
type StructuralPipeline struct {
	source   string
	newGates func() []gate.Gate[DesignInput]
}

func NewStructuralPipeline(source string, gates ...gate.Gate[DesignInput]) *StructuralPipeline {
	return &StructuralPipeline{source: source, newGates: func() []gate.Gate[DesignInput] { return gates }}
}

// Run returns the diagnostic result even when a check fails. The error lets
// callers distinguish operational failure from actionable review findings.
func (p *StructuralPipeline) Run(ctx context.Context, input DesignInput) (*gate.StructuralDesignReviewResult, error) {
	r := &gate.StructuralDesignReviewResult{Source: p.source, ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true,
		ChecksRun: []string{}, CheckResults: []gate.StructuralCheck{}, Findings: []gate.Finding{}, Disposition: gate.StructuralPreconditionPassed,
		Limitations: []string{"Rule-based checks cannot judge design content.", "The knowledge check looks for references to a bounded set of matching project decisions.", "Security heuristics cannot establish security correctness."}}
	reasons := make(map[string]string, len(DesignDimensions))
	for _, dim := range DesignDimensions {
		reasons[dim.Name] = gate.ReasonNoGateRegistered
	}
	var gates []gate.Gate[DesignInput]
	if p.newGates != nil {
		gates = p.newGates()
	}
	completed := 0
	incomplete := len(gates) == 0
	var firstErr error
	for _, g := range gates {
		if g == nil {
			incomplete = true
			continue
		}
		if err := ctx.Err(); err != nil {
			incomplete = true
			break
		}
		name := g.Name()
		r.ChecksRun = append(r.ChecksRun, name)
		findings, err := g.Check(ctx, input)
		check := gate.StructuralCheck{Name: name, Completed: err == nil}
		if err != nil {
			check.Error = err.Error()
			incomplete = true
			if firstErr == nil {
				firstErr = err
			}
		}
		if check.Completed {
			completed++
		}
		if declaration, ok := g.(gate.CategoryDeclarer); ok {
			for _, category := range declaration.DeclaredCategories() {
				reason := declaration.ReasonFor(category)
				if err != nil {
					if reason == "" {
						reason = "check did not complete"
					}
					check.Error = reason
				}
				reasons[category] = reason
			}
		}
		r.CheckResults = append(r.CheckResults, check)
		r.Findings = append(r.Findings, findings...)
	}
	if err := ctx.Err(); err != nil {
		incomplete = true
		firstErr = err
	}
	// Diagnostic coverage names unjudged dimensions without calculating a score.
	for _, dim := range DesignDimensions {
		if reason := reasons[dim.Name]; reason != "" {
			r.Unevaluated = append(r.Unevaluated, gate.UnevaluatedDimension{Name: dim.Name, Reason: reason})
		}
	}
	for _, f := range r.Findings {
		switch strings.ToUpper(strings.TrimSpace(f.Severity)) {
		case "LOW", "INFO", "SUGGESTION":
		default:
			r.Disposition = gate.DispositionNeedsRevision
		}
		if IsBlockingDesignFinding(f) {
			r.Disposition = gate.DispositionNeedsRevision
		}
	}
	noSearchTerms := reasons[ConstraintCoverageDimension] == gate.ReasonNoSearchableDesignTerms
	if incomplete || (noSearchTerms && r.Disposition == gate.StructuralPreconditionPassed) {
		r.UnableToEvaluate = true
		r.Disposition = gate.DispositionUnableToEvaluate
	}
	switch r.Disposition {
	case gate.StructuralPreconditionPassed:
		r.Summary = "Structural precondition passed. Rule-based checks cannot judge design content; independent review approval is required. Design and task status are unchanged."
	case gate.DispositionNeedsRevision:
		r.Summary = "Structural checks require revision. Independent review approval is required. Design and task status are unchanged."
	default:
		r.Summary = fmt.Sprintf("Unable to evaluate structural precondition: completed %d checks. Independent review approval is required. Design and task status are unchanged.", completed)
		if noSearchTerms {
			r.Summary += " Add searchable domain context to problem analysis or proposed solution."
		} else if reasons[ConstraintCoverageDimension] == gate.ReasonKBSearchUnavailable {
			r.Summary += " Restore project decision search and rerun designs review."
		} else if reasons[ConstraintCoverageDimension] == gate.ReasonKBDecisionUncheckable {
			r.Summary += " Repair the decision evidence and rerun designs review."
		}
	}
	return r, firstErr
}
