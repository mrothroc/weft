package review

import (
	"errors"
	"math"
)

// Disposition constants returned by DeriveDisposition and used
// throughout the review pipeline. Values are identical to
// internal/gate.DispositionApproved / DispositionNeedsRevision so the
// two packages remain interchangeable until the shim retires.
//
// DispositionUnableToEvaluate is not a scored verdict. It is returned
// when a coverage-accounting run judged nothing, so a JSON consumer can
// tell it apart from a real score of 0 (Evaluated true, NEEDS_REVISION).
const (
	DispositionApproved         = "APPROVED"
	DispositionNeedsRevision    = "NEEDS_REVISION"
	DispositionUnableToEvaluate = "UNABLE_TO_EVALUATE"
)

// ErrUnableToEvaluate is the sentinel for a coverage-accounting run whose
// evaluated weight is zero. Callers distinguish it with errors.Is. It is not
// a score of 0.
var ErrUnableToEvaluate = errors.New("review: unable to evaluate; no dimension was judged")

// ReasonNoGateRegistered, ReasonNoKBDecisionsFound and ReasonNoSecurityFinding
// are the reasons an unevaluated dimension can carry. They are values of one
// map, not three scoring paths.
const (
	ReasonNoGateRegistered   = "no gate registered"
	ReasonNoKBDecisionsFound = "no KB decisions found"
	ReasonNoSecurityFinding  = "no security finding"
)

// evaluatedWeightEpsilon is the zero-weight guard. Adding the dimension
// weights is not exact (0.25+0.15+0.20+0.10 leaves a tiny non-zero residual
// instead of exactly 0.70), so a denominator of 1e-16 must not be treated as
// a real weight: dividing by it neither raises nor yields NaN, and the
// garbage score would reach a threshold comparison. Anything at or below this
// bound is inability.
const evaluatedWeightEpsilon = 1e-9

// UnevaluatedDimension names a dimension that was excluded from the score
// and why. Name matches Dimension.Name.
type UnevaluatedDimension struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// Coverage is the evaluation-coverage signal Score cannot infer from
// findings. A clean dimension and an unjudged dimension both have zero
// findings. Evaluated lists dimension names a declarer said were judged
// on this run. Reasons is required for every dimension name that is not
// in Evaluated. A missing key is not a declaration.
type Coverage struct {
	Evaluated map[string]bool
	Reasons   map[string]string
}

// ScoreOutcome is the scored result plus the coverage the number was
// computed from. Evaluated false means inability, not a numeric verdict.
// A JSON consumer tells the two zeros apart with Evaluated (and, on
// ReviewResult, DispositionUnableToEvaluate) without seeing the Go error.
type ScoreOutcome struct {
	Score       float64
	Evaluated   bool
	Unevaluated []UnevaluatedDimension
	// UnknownSeverities names, in order, every finding severity that was not
	// a canonical severity after normalizing. Such a finding is priced
	// fail-safe (most-severe cost, or a blocking severity-cap score) but is
	// recorded here so a map miss is never indistinguishable from a
	// legitimate zero-cost severity. Assert on this signal, never on the
	// numeric cost.
	UnknownSeverities []string
}

// Dimension defines a scoring dimension with a weight.
//
// The Name field should match the Category field of findings that
// belong to this dimension. Field shape is intentionally identical to
// internal/gate.Dimension so the converters in convert.go can copy
// field-by-field. Dimension is owned here (rather than in internal/gate
// alone) so Score below is self-contained and the package compiles
// without an import cycle back into internal/gate.
type Dimension struct {
	Name   string
	Weight float64
	Mode   string
}

const (
	// ScoreModeWeightedQuality is the default scoring mode: each dimension has
	// a weight and a per-finding severity cost; penalty is capped at 1.0 per
	// dimension; final score is sum(weight*(1-penalty))*100.
	// Approve when score >= threshold.
	ScoreModeWeightedQuality = ""

	// ScoreModeSeverityCap switches Score from weighted quality scoring
	// to count-cap scoring: CRITICAL/HIGH are immediate blockers,
	// MEDIUM/LOW count against a weighted advisory budget, and INFO is ignored.
	// Approve when score <= threshold (lower is better; zero means clean).
	ScoreModeSeverityCap = "severity_cap"

	// SeverityCapBlockingScore is intentionally much larger than any
	// reasonable advisory finding cap, so one CRITICAL/HIGH finding
	// forces rejection.
	SeverityCapBlockingScore = 999.0

	// maxSeverityCapThreshold is the upper boundary of the legacy
	// heuristic range (1 < t <= 24) used by isSeverityCapThreshold.
	// Kept for backward-compat with DeriveDisposition callers that pass
	// a raw threshold rather than an explicit ScoringPolicy.
	maxSeverityCapThreshold = 24.0
)

// ScoringPolicy bundles the scoring mode and threshold for a pipeline run.
// Construct it from Dimension.Mode using ScoringPolicyFromDimensions so the
// mode decision is made once at Pipeline construction time rather than
// re-derived per DeriveDisposition call.
type ScoringPolicy struct {
	// Mode is one of ScoreModeWeightedQuality ("") or ScoreModeSeverityCap.
	Mode string
	// Threshold is the approval boundary.
	// WeightedQuality: approve when the 0-100 score >= Threshold. Callers may
	// supply the documented normalized [0,1] boundary; constructors convert it
	// to this internal scale.
	// SeverityCap:     approve when score <= Threshold.
	Threshold float64
}

// ScoringPolicyFromDimensions derives the ScoringPolicy from a set of
// dimensions and a threshold. The mode is SeverityCap when any dimension
// carries ScoreModeSeverityCap; otherwise WeightedQuality.
func ScoringPolicyFromDimensions(dims []Dimension, threshold float64) ScoringPolicy {
	for _, d := range dims {
		if d.Mode == ScoreModeSeverityCap {
			return ScoringPolicy{Mode: ScoreModeSeverityCap, Threshold: threshold}
		}
	}
	return ScoringPolicy{Mode: ScoreModeWeightedQuality, Threshold: weightedQualityThreshold(threshold)}
}

// ScoringPolicyFromThreshold derives a ScoringPolicy from a raw threshold
// using the legacy numeric heuristic: 1 < t <= 24 implies severity-cap mode.
// Use this only when no Dimension slice is available; prefer
// ScoringPolicyFromDimensions for new code.
func ScoringPolicyFromThreshold(threshold float64) ScoringPolicy {
	if threshold > 1.0 && threshold <= maxSeverityCapThreshold {
		return ScoringPolicy{Mode: ScoreModeSeverityCap, Threshold: threshold}
	}
	return ScoringPolicy{Mode: ScoreModeWeightedQuality, Threshold: weightedQualityThreshold(threshold)}
}

// weightedQualityThreshold converts the process-YAML scale ([0,1]) to the
// review pipeline's display/runtime scale ([0,100]). Values above 1 are
// retained for compatibility with compiled gate defaults such as 70.0.
func weightedQualityThreshold(threshold float64) float64 {
	if threshold >= 0 && threshold <= 1 {
		return threshold * 100
	}
	return threshold
}

// DeriveDispositionWithPolicy returns "APPROVED" or "NEEDS_REVISION" based on
// the score and an explicit ScoringPolicy.
// This is the preferred call path; use DeriveDisposition only when you have a
// raw threshold and no Dimension slice at hand.
func DeriveDispositionWithPolicy(score float64, policy ScoringPolicy) string {
	if policy.Mode == ScoreModeSeverityCap {
		if score <= policy.Threshold {
			return DispositionApproved
		}
		return DispositionNeedsRevision
	}
	if score >= policy.Threshold {
		return DispositionApproved
	}
	return DispositionNeedsRevision
}

// OrderedSeverities defines the canonical severity ordering from most
// to least severe. Used for consistent display ordering in summaries
// and reports.
var OrderedSeverities = []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO"}

// SeverityCost maps finding severity strings to their penalty costs.
// Higher values represent more impactful findings.
var SeverityCost = map[string]float64{
	"CRITICAL": 1.0,
	"HIGH":     0.75,
	"MEDIUM":   0.50,
	"LOW":      0.25,
	"INFO":     0.10,
}

// Score calculates a weighted score from findings and dimensions.
//
// Algorithm:
//  1. For each dimension, accumulate penalty from findings whose
//     Category matches dimension.Name.
//  2. Each finding adds SeverityCostOf(finding.Severity) to that
//     dimension's penalty, after normalizing the severity. A severity
//     that is not canonical after normalizing is priced fail-safe at
//     the most-severe cost (see failSafeSeverityCost) and recorded in
//     the outcome's UnknownSeverities.
//  3. Per-dimension penalty is capped at 1.0.
//  4. score = sum(weight * (1 - cappedPenalty)) * 100
//
// Zero findings produces score 100 (assuming total weight sums to 1.0).
// All dimensions at max penalty produces score 0.
//
// When any dimension uses ScoreModeSeverityCap, the calculation
// switches to SeverityCapScore (severity-cap mode is "winner takes
// all" — one CRITICAL/HIGH triggers blocking regardless of dimension
// weighting).
func Score(findings []Finding, dimensions []Dimension) float64 {
	// Fully-evaluated path. Callers that have not opted into coverage
	// accounting, and direct Score callers, keep today's number.
	evaluated := make(map[string]bool, len(dimensions))
	for _, dim := range dimensions {
		evaluated[dim.Name] = true
	}
	outcome, err := ScoreWithCoverage(findings, dimensions, Coverage{Evaluated: evaluated})
	if err != nil || !outcome.Evaluated {
		// A fully-evaluated call has no unevaluated weight, so this is a
		// programmer error (empty dimension slice), not a verdict. Return 0
		// with the historical fully-evaluated meaning rather than NaN.
		return 0
	}
	return outcome.Score
}

// ScoreWithCoverage scores findings over the dimensions Coverage says were
// judged. A dimension absent from Coverage.Evaluated is excluded from both
// the numerator and the denominator, and named in the outcome with its reason.
//
// Severity-cap mode does not consult Coverage. It is a finding count, not a
// weighted ratio, and renormalizing a count would change plan-review scores.
//
// The zero-evaluated-weight branch returns before any division. A denominator
// near zero does not raise and is neither NaN nor a verdict; it must not
// reach DeriveDispositionWithPolicy or ReviewResult.Score as a number.
func ScoreWithCoverage(findings []Finding, dimensions []Dimension, cov Coverage) (ScoreOutcome, error) {
	if usesSeverityCapMode(dimensions) {
		return scoreSeverityCap(findings), nil
	}

	evaluated := cov.Evaluated
	if evaluated == nil {
		evaluated = map[string]bool{}
	}

	var evaluatedWeight float64
	var numerator float64
	unevaluated := make([]UnevaluatedDimension, 0)
	cls := classifySeverities(findings)
	for _, dim := range dimensions {
		if !evaluated[dim.Name] {
			reason := ""
			if cov.Reasons != nil {
				reason = cov.Reasons[dim.Name]
			}
			unevaluated = append(unevaluated, UnevaluatedDimension{Name: dim.Name, Reason: reason})
			continue
		}
		var penalty float64
		for _, f := range findings {
			if f.Category == dim.Name {
				penalty += cls.costOf(f.Severity)
			}
		}
		if penalty > 1.0 {
			penalty = 1.0
		}
		evaluatedWeight += dim.Weight
		numerator += dim.Weight * (1.0 - penalty)
	}

	// Guard before the division. evaluatedWeightEpsilon, not == 0: summing
	// the weight slice is not exact, and a 1e-16 denominator divides without
	// raising into a garbage score that is neither NaN nor a verdict.
	if evaluatedWeight <= evaluatedWeightEpsilon {
		return ScoreOutcome{Evaluated: false, Unevaluated: unevaluated, UnknownSeverities: cls.unknown}, ErrUnableToEvaluate
	}

	// Divide only when something was excluded. An empty unevaluated list is
	// the legacy formula, sum(weight*(1-penalty))*100, with no division.
	// AC5's control is that a fully-evaluated run scores identically, and
	// "identically" has to be bit-identical: float addition of a weight slice
	// is not exact (0.25+0.15+0.20+0.10 leaves a tiny non-zero residual
	// instead of exactly 0.70), so dividing a fully-evaluated numerator by
	// that sum changes the low bits. It would
	// also change a caller whose weights do not sum to 1.0. json_factory
	// builds Dimensions from JSON config, and a config summing to 0.8 scored
	// a maximum of 80 before; dividing would silently raise that ceiling to
	// 100. The numerator-only form is still wrong ONCE a dimension is
	// excluded: a clean design whose judged dimensions sum to 0.70 would score 70,
	// so a threshold of 70 would mean 100 percent of what was
	// judged. Division is confined to that path, which is what AC2 requires
	// and what AC5 calls its control.
	var score float64
	if len(unevaluated) == 0 {
		score = numerator * 100
	} else {
		score = (numerator / evaluatedWeight) * 100
	}
	if math.IsNaN(score) || math.IsInf(score, 0) {
		return ScoreOutcome{Evaluated: false, Unevaluated: unevaluated, UnknownSeverities: cls.unknown}, ErrUnableToEvaluate
	}
	return ScoreOutcome{Score: score, Evaluated: true, Unevaluated: unevaluated, UnknownSeverities: cls.unknown}, nil
}

// severityClassification is the shared classification of a finding set: the
// fail-safe cost for each severity plus the order-preserving list of
// severities that were not canonical after normalizing. Both scoring modes use
// it so the normalization rule lives in exactly one place.
type severityClassification struct {
	costs   map[string]float64
	unknown []string
}

// classifySeverities normalizes every distinct severity once and separates the
// known costs from the unknowns. Normalizing the whole set up front (rather
// than per finding) also keeps UnknownSeverities free of duplicates and in
// first-seen order.
func classifySeverities(findings []Finding) severityClassification {
	cls := severityClassification{costs: make(map[string]float64, len(findings))}
	for _, f := range findings {
		key := NormalizeSeverity(f.Severity)
		if _, done := cls.costs[key]; done {
			continue
		}
		if cost, known := SeverityCostOf(f.Severity); known {
			cls.costs[key] = cost
			continue
		}
		// A miss is fail-safe; record it once. Dedup is by normalized key
		// (the same key that decides known), so the costs map short-circuit
		// above already prevents a duplicate entry.
		cls.costs[key] = failSafeSeverityCost
		cls.unknown = append(cls.unknown, f.Severity)
	}
	return cls
}

// costOf returns the classified cost for a finding severity.
func (c severityClassification) costOf(severity string) float64 {
	return c.costs[NormalizeSeverity(severity)]
}

// failSafeSeverityCost is the penalty applied to a finding whose severity is
// not canonical after normalizing. It is the table maximum — the literal
// definition of "most severe" — so an unknown severity can never be cheaper
// than the worst real finding: inability to evaluate a severity is not a pass.
// The raw string is also recorded in ScoreOutcome.UnknownSeverities.
var failSafeSeverityCost = maxSeverityCost()

// maxSeverityCost returns the largest cost in SeverityCost. It panics on an
// empty table rather than yielding 0, which would silently reintroduce the
// zero-cost miss this package exists to remove.
func maxSeverityCost() float64 {
	found := false
	var max float64
	for _, cost := range SeverityCost {
		if !found || cost > max {
			max = cost
			found = true
		}
	}
	if !found {
		panic("review: SeverityCost is empty; cannot derive a fail-safe severity cost")
	}
	return max
}

func usesSeverityCapMode(dimensions []Dimension) bool {
	for _, dim := range dimensions {
		if dim.Mode == ScoreModeSeverityCap {
			return true
		}
	}
	return false
}

// SeverityCapScore returns a count-style score for severity-cap
// thresholds. CRITICAL/HIGH return SeverityCapBlockingScore (immediate
// rejection); MEDIUM counts as 3 advisory points; LOW counts as 1 advisory
// point; INFO is ignored; a severity that is not canonical after normalizing
// is treated exactly like CRITICAL/HIGH (SeverityCapBlockingScore), because in
// this mode zero means clean and an unknown must never read as clean. Use
// scoreSeverityCap when the caller also needs the unknowns recorded.
func SeverityCapScore(findings []Finding) float64 {
	return scoreSeverityCap(findings).Score
}

// scoreSeverityCap is the severity-cap scoring path with the unknowns attached
// to the outcome, so ScoreWithCoverage can surface them without a second
// classification pass. It scans ALL findings: a blocking severity anywhere in
// the set forces SeverityCapBlockingScore, but an unknown later in the set is
// still recorded, so UnknownSeverities names every non-canonical severity.
func scoreSeverityCap(findings []Finding) ScoreOutcome {
	var score float64
	blocking := false
	seen := make(map[string]bool)
	var unknown []string
	for _, f := range findings {
		switch NormalizeSeverity(f.Severity) {
		case "CRITICAL", "HIGH":
			blocking = true
		case "MEDIUM":
			score += 3
		case "LOW":
			score++
		case "INFO":
			continue
		default:
			// Zero means clean/approve in this mode, so an unknown must never
			// contribute zero (nor any advisory count). Treat it exactly like
			// CRITICAL/HIGH: the run is blocked at SeverityCapBlockingScore.
			blocking = true
			key := NormalizeSeverity(f.Severity)
			if !seen[key] {
				seen[key] = true
				unknown = append(unknown, f.Severity)
			}
		}
	}
	if blocking {
		return ScoreOutcome{Score: SeverityCapBlockingScore, Evaluated: true, UnknownSeverities: unknown}
	}
	return ScoreOutcome{Score: score, Evaluated: true, UnknownSeverities: unknown}
}
