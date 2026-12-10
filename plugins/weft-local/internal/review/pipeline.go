package review

import (
	"context"
	"fmt"
	"strings"
)

// CategoryDeclarer is the optional coverage declaration a gate implements
// when its pipeline has a dimension that may go unjudged. A gate that does
// not implement it has not opted the run into coverage accounting. It does
// not mean "declares nothing" and it does not mean "declares everything".
//
// DeclaredCategories returns the dimension names this gate judges. ReasonFor
// returns a run-scoped reason when this gate could not judge a dimension it
// otherwise owns, and empty when it judged the dimension or has nothing to
// say. Empty means "no extra reason", not "unevaluated".
type CategoryDeclarer interface {
	DeclaredCategories() []string
	ReasonFor(dimensionName string) string
}

// Gate defines a single quality check that can inspect an artifact of
// type T and produce zero or more findings.
//
// Gate[T] is canonical here alongside the Finding /
// ReviewResult / Dimension types it produces. Other plugins that need
// a typed pipeline build their own per the plugin equivalence contract;
// co-locating the SDLC pipeline with the SDLC review DTOs makes the
// dependency direction explicit.
type Gate[T any] interface {
	// Name returns a human-readable identifier for this gate.
	Name() string

	// Check evaluates the artifact and returns zero or more findings.
	// A non-nil error indicates the gate itself failed (e.g. a
	// network issue), not that the artifact has quality problems —
	// quality problems are findings.
	Check(ctx context.Context, artifact T) ([]Finding, error)
}

// Pipeline holds an ordered sequence of gates and runs them against an
// artifact. After all gates have been executed the pipeline scores the
// aggregated findings using the configured dimensions and threshold,
// populating ReviewResult.Score, ReviewResult.Disposition, and
// ReviewResult.Source.
//
// The ScoringPolicy is derived once from the Dimensions at construction time
// and stored on the Pipeline so Run never re-derives it per call.
type Pipeline[T any] struct {
	gates        []Gate[T]
	dimensions   []Dimension
	policy       ScoringPolicy
	source       string
	blockFinding func(Finding) bool
}

// NewPipeline creates a pipeline from the given gates, executed in
// order. The source tag identifies the pipeline origin (e.g. "local"
// or "cloud"). Dimensions and threshold configure the weighted scoring
// algorithm that runs after all gates have produced their findings.
//
// The ScoringPolicy is derived from the Dimensions at construction time using
// ScoringPolicyFromDimensions, so the mode decision is made once and reused
// across all Run calls.
func NewPipeline[T any](source string, dimensions []Dimension, threshold float64, gates ...Gate[T]) *Pipeline[T] {
	return &Pipeline[T]{
		gates:      gates,
		dimensions: dimensions,
		policy:     ScoringPolicyFromDimensions(dimensions, threshold),
		source:     source,
	}
}

// Append adds a gate to the end of the pipeline for dynamic
// composition.
func (p *Pipeline[T]) Append(g Gate[T]) {
	p.gates = append(p.gates, g)
}

// WithBlockingFinding registers a predicate that forces the pipeline
// result to NEEDS_REVISION whenever any aggregated finding matches.
// This is opt-in and independent of the score/threshold path: a
// passing score with a matching blocker still produces NEEDS_REVISION.
//
// Use this for findings whose presence must veto approval regardless
// of dimension weighting — for example, missing required design
// sections, where a single dimension's penalty is capped before the
// score crosses the approval threshold.
//
// Passing a nil predicate clears the blocker. Calling more than once
// replaces the previous predicate (no chaining); compose multiple
// checks inside a single predicate if needed.
func (p *Pipeline[T]) WithBlockingFinding(pred func(Finding) bool) *Pipeline[T] {
	p.blockFinding = pred
	return p
}

// Run executes every gate against the artifact and aggregates all
// findings. All gates are executed regardless of individual gate
// errors; if any gate returns an error, Run returns the first error
// encountered alongside whatever findings were collected up to that
// point.
//
// After aggregating findings, Run calculates the weighted score using
// the pipeline's dimensions and derives the disposition from the
// threshold. ReviewResult.Source is set to the pipeline's source tag.
func (p *Pipeline[T]) Run(ctx context.Context, artifact T) (*ReviewResult, error) {
	var (
		allFindings = make([]Finding, 0)
		firstErr    error
	)
	for _, g := range p.gates {
		findings, err := g.Check(ctx, artifact)
		allFindings = append(allFindings, findings...)
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// Coverage is computed after Check, from declarations, never from
	// "a finding exists". Opt-in is per run: if no gate implements
	// CategoryDeclarer, every dimension is evaluated and ScoreWithCoverage
	// reduces to Score. Fail-closed here would turn code and plan reviews,
	// which share this Pipeline and do not declare, into an inability result.
	// Fail-open once a sibling declarer exists would re-award undeclared weight.
	cov, optedIn := coverageForRun(p.gates, p.dimensions)
	outcome, scoreErr := ScoreWithCoverage(allFindings, p.dimensions, cov)
	// Finish scoring, callbacks and diagnostics using the original values
	// before normalizing the findings that leave the pipeline.
	unable := scoreErr != nil || !outcome.Evaluated
	score, disposition := 0.0, DispositionUnableToEvaluate
	unevaluated := outcome.Unevaluated
	if !unable {
		score = outcome.Score
		disposition = DeriveDispositionWithPolicy(score, p.policy)
		if disposition == DispositionApproved && p.blockFinding != nil {
			for _, finding := range allFindings {
				if p.blockFinding(finding) {
					disposition = DispositionNeedsRevision
					break
				}
			}
		}
		if !optedIn {
			unevaluated = nil
		}
	}
	summary := buildPipelineSummary(allFindings, score, disposition, unevaluated, outcome.UnknownSeverities)
	for i := range allFindings {
		severity := NormalizeSeverity(allFindings[i].Severity)
		if _, known := SeverityCostOf(severity); !known {
			severity = "CRITICAL"
		}
		allFindings[i].Severity = severity
	}

	return &ReviewResult{
		Source:            p.source,
		Score:             score,
		UnableToEvaluate:  unable,
		Disposition:       disposition,
		Findings:          allFindings,
		Unevaluated:       unevaluated,
		UnknownSeverities: outcome.UnknownSeverities,
		Summary:           summary,
	}, firstErr
}

// coverageForRun applies the four coverage rules.
//
//  1. No CategoryDeclarer in the run: every dimension is evaluated.
//  2. Otherwise a dimension is evaluated iff some declarer lists it and no
//     declarer supplies a non-empty ReasonFor.
//  3. A dimension nobody lists is unevaluated with ReasonNoGateRegistered,
//     unless a declarer supplies a more specific reason.
//  4. Data-dependent non-evaluation is that ReasonFor value, not a finding.
//
// The bool is whether the run opted in. Callers that did not opt in must not
// surface an unevaluated list.
func coverageForRun[T any](gates []Gate[T], dimensions []Dimension) (Coverage, bool) {
	declarers := make([]CategoryDeclarer, 0)
	for _, g := range gates {
		if d, ok := g.(CategoryDeclarer); ok {
			declarers = append(declarers, d)
		}
	}
	evaluated := make(map[string]bool, len(dimensions))
	reasons := make(map[string]string)
	if len(declarers) == 0 {
		for _, dim := range dimensions {
			evaluated[dim.Name] = true
		}
		return Coverage{Evaluated: evaluated}, false
	}

	declared := map[string]bool{}
	for _, d := range declarers {
		for _, name := range d.DeclaredCategories() {
			declared[name] = true
		}
	}
	for _, dim := range dimensions {
		var reason string
		for _, d := range declarers {
			if r := d.ReasonFor(dim.Name); r != "" {
				reason = r
				break
			}
		}
		switch {
		case reason != "":
			reasons[dim.Name] = reason
		case declared[dim.Name]:
			evaluated[dim.Name] = true
		default:
			reasons[dim.Name] = ReasonNoGateRegistered
		}
	}
	return Coverage{Evaluated: evaluated, Reasons: reasons}, true
}

// buildPipelineSummary generates a human-readable summary from
// findings, score, and disposition. Used by Pipeline.Run to populate
// ReviewResult.Summary.
//
// Counts are keyed by NormalizeSeverity so a non-canonical severity is counted
// under its canonical bucket (the same normalization the scorer uses). A
// severity that is unknown after normalizing is not silently folded into the
// canonical parts: it is named in a trailing note.
func buildPipelineSummary(findings []Finding, score float64, disposition string, unevaluated []UnevaluatedDimension, unknown []string) string {
	unable := ""
	if len(unevaluated) > 0 {
		parts := make([]string, 0, len(unevaluated))
		for _, u := range unevaluated {
			parts = append(parts, fmt.Sprintf("%s (%s)", u.Name, u.Reason))
		}
		unable = " Unevaluated: " + strings.Join(parts, "; ") + "."
	}
	if len(findings) == 0 {
		return fmt.Sprintf("No findings. Score: %.1f. %s%s%s", score, disposition, unable, unknownSeveritiesNote(unknown))
	}
	counts := map[string]int{}
	for _, f := range findings {
		counts[NormalizeSeverity(f.Severity)]++
	}
	var parts []string
	for _, sev := range OrderedSeverities {
		if n, ok := counts[sev]; ok {
			parts = append(parts, fmt.Sprintf("%d %s", n, strings.ToLower(sev)))
		}
	}
	return fmt.Sprintf("%d findings%s. Score: %.1f. %s%s%s",
		len(findings), formatSeverityParts(parts), score, disposition, unable, unknownSeveritiesNote(unknown))
}

// formatSeverityParts renders the per-severity breakdown segment of the
// summary. When there are no canonical buckets to name (for example every
// finding's severity is unknown after normalizing), the segment is omitted
// entirely rather than leaving a dangling ": "; the unknown-severities note
// already names those findings.
func formatSeverityParts(parts []string) string {
	if len(parts) == 0 {
		return ""
	}
	return ": " + strings.Join(parts, ", ")
}

// unknownSeveritiesNote renders the trailing note naming severities that were
// not canonical after normalizing. It is empty when there are none, so the
// canonical summary text is unchanged.
func unknownSeveritiesNote(unknown []string) string {
	if len(unknown) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(unknown))
	for _, s := range unknown {
		quoted = append(quoted, fmt.Sprintf("%q", s))
	}
	return " Unknown severities (priced fail-safe): " + strings.Join(quoted, ", ") + "."
}
