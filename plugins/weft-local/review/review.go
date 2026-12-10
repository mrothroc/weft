// Package review re-exports the SDLC review DTOs that live at
// plugins/weft-local/internal/review so they are importable from
// outside the plugin's internal/ tree.
//
// The canonical definitions still live in
// wefthq.dev/weft/plugins/weft-local/internal/review. Go's
// internal-package rule means packages outside plugins/weft-local/
// cannot import that path directly. An earlier change migrated the
// production reader sites in core off the legacy gate package onto the
// plugin DTOs; those sites live under wefthq.dev/weft/internal/*
// and therefore cannot reach the internal package.
//
// This facade re-exports the canonical types via Go type aliases so
// external sites can read fields through the plugin DTO without
// adopting a different physical type. Type aliases are exact
// identities — code holding a review.Finding (this package) is the
// same value as code holding internalreview.Finding (the canonical
// package); marshal / unmarshal / round-trip behavior is identical.
//
// Helper functions (ToCoreResult, FromCoreResult, Score,
// DeriveDisposition, etc.) are re-exposed as thin pass-through
// functions because Go does not allow function aliases. The wrappers
// add no logic — they call the canonical implementation.
package review

import (
	coreresult "wefthq.dev/weft/core/result"
	internalreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
)

// Type aliases to the canonical definitions in
// plugins/weft-local/internal/review. Go aliases are exact identities;
// review.Finding (this package) and internalreview.Finding are the
// same type. JSON round-trips are byte-equivalent and any function
// that accepts one accepts the other.
type (
	// Finding mirrors internalreview.Finding.
	Finding = internalreview.Finding
	// OutOfScopeConcern mirrors internalreview.OutOfScopeConcern.
	OutOfScopeConcern = internalreview.OutOfScopeConcern
	// ReviewResult mirrors internalreview.ReviewResult.
	ReviewResult = internalreview.ReviewResult
	// ReviewResponse mirrors reviewadapter.ReviewResponse — the
	// MCP-tool-output shape used by weft-local's review tools.
	ReviewResponse = reviewadapter.ReviewResponse
	// Usage mirrors internalreview.Usage.
	Usage = internalreview.Usage
	// Dimension mirrors internalreview.Dimension.
	Dimension = internalreview.Dimension
)

// Gate mirrors internalreview.Gate[T] — the typed quality-check
// interface produced by SDLC review pipelines. Added when the typed
// Pipeline machinery moved out of internal/gate into the canonical
// plugin home.
type Gate[T any] = internalreview.Gate[T]

// Pipeline mirrors internalreview.Pipeline[T] — the typed gate
// pipeline runner.
type Pipeline[T any] = internalreview.Pipeline[T]

// NewPipeline re-exports internalreview.NewPipeline.
func NewPipeline[T any](source string, dimensions []Dimension, threshold float64, gates ...Gate[T]) *Pipeline[T] {
	return internalreview.NewPipeline[T](source, dimensions, threshold, gates...)
}

// Disposition string constants. Re-declared (not aliased — Go does not
// permit alias declarations on untyped string constants) but values
// are identical to internalreview.DispositionApproved /
// internalreview.DispositionNeedsRevision.
const (
	DispositionApproved         = internalreview.DispositionApproved
	DispositionNeedsRevision    = internalreview.DispositionNeedsRevision
	DispositionUnableToEvaluate = internalreview.DispositionUnableToEvaluate

	ReasonNoGateRegistered   = internalreview.ReasonNoGateRegistered
	ReasonNoKBDecisionsFound = internalreview.ReasonNoKBDecisionsFound
	ReasonNoSecurityFinding  = internalreview.ReasonNoSecurityFinding
)

// ErrUnableToEvaluate re-exports the inability sentinel. A score of 0 is not
// this error. Callers distinguish them with errors.Is.
var ErrUnableToEvaluate = internalreview.ErrUnableToEvaluate

type (
	UnevaluatedDimension = internalreview.UnevaluatedDimension
	Coverage             = internalreview.Coverage
	ScoreOutcome         = internalreview.ScoreOutcome
	CategoryDeclarer     = internalreview.CategoryDeclarer
)

// ScoreModeSeverityCap re-exports the internalreview constant.
const ScoreModeSeverityCap = internalreview.ScoreModeSeverityCap

// SeverityCapBlockingScore re-exports the internalreview constant.
const SeverityCapBlockingScore = internalreview.SeverityCapBlockingScore

// OrderedSeverities re-exports the internalreview ordering.
//
//nolint:gochecknoglobals // mirrors a package-level slice.
var OrderedSeverities = internalreview.OrderedSeverities

// SeverityCost re-exports the internalreview map.
//
//nolint:gochecknoglobals // mirrors a package-level map.
var SeverityCost = internalreview.SeverityCost

// SeverityCostOf re-exports internalreview.SeverityCostOf, the normalizing
// accessor for SeverityCost. Callers that would reach for SeverityCost
// directly should use this so a non-canonical severity is not silently priced
// as zero.
func SeverityCostOf(severity string) (float64, bool) {
	return internalreview.SeverityCostOf(severity)
}

// Score re-exports internalreview.Score. It is the fully-evaluated path and
// returns today's number. Coverage-accounting callers use ScoreWithCoverage.
func Score(findings []Finding, dimensions []Dimension) float64 {
	return internalreview.Score(findings, dimensions)
}

// ScoreWithCoverage re-exports internalreview.ScoreWithCoverage.
func ScoreWithCoverage(findings []Finding, dimensions []Dimension, cov Coverage) (ScoreOutcome, error) {
	return internalreview.ScoreWithCoverage(findings, dimensions, cov)
}

// SeverityCapScore re-exports internalreview.SeverityCapScore.
func SeverityCapScore(findings []Finding) float64 {
	return internalreview.SeverityCapScore(findings)
}

// ScoringPolicy mirrors internalreview.ScoringPolicy — the explicit
// mode+threshold pair consumed by DeriveDispositionWithPolicy.
type ScoringPolicy = internalreview.ScoringPolicy

// ScoringPolicyFromDimensions re-exports internalreview.ScoringPolicyFromDimensions.
func ScoringPolicyFromDimensions(dims []Dimension, threshold float64) ScoringPolicy {
	return internalreview.ScoringPolicyFromDimensions(dims, threshold)
}

// DeriveDispositionWithPolicy re-exports internalreview.DeriveDispositionWithPolicy.
// Prefer this over DeriveDisposition when an explicit ScoringPolicy is available.
func DeriveDispositionWithPolicy(score float64, policy ScoringPolicy) string {
	return internalreview.DeriveDispositionWithPolicy(score, policy)
}

// DeriveDisposition returns "APPROVED" when the score satisfies the threshold.
// The scoring mode is inferred from the threshold value using the legacy
// heuristic (1 < t <= 24 → severity-cap). Prefer DeriveDispositionWithPolicy
// when an explicit ScoringPolicy is available.
func DeriveDisposition(score float64, threshold float64) string {
	return internalreview.DeriveDispositionWithPolicy(score, internalreview.ScoringPolicyFromThreshold(threshold))
}

// ToCoreResult re-exports internalreview.ToCoreResult.
func ToCoreResult(rr ReviewResult, gateName string) (coreresult.Result, error) {
	return internalreview.ToCoreResult(rr, gateName)
}

// FromCoreResult re-exports internalreview.FromCoreResult.
func FromCoreResult(cr coreresult.Result) (ReviewResult, error) {
	return internalreview.FromCoreResult(cr)
}

// FormatMCP re-exports reviewadapter.FormatMCP — formats a
// ReviewResponse as JSON for MCP tool output.
func FormatMCP(resp *ReviewResponse) (string, error) {
	return reviewadapter.FormatMCP(resp)
}

// FormatCLI re-exports reviewadapter.FormatCLI — formats a
// ReviewResponse as human-readable text for CLI output.
func FormatCLI(resp *ReviewResponse) string {
	return reviewadapter.FormatCLI(resp)
}

// StructuralDesignReviewResult exposes the scoreless local design evidence contract.
type StructuralDesignReviewResult = internalreview.StructuralDesignReviewResult

const StructuralPreconditionPassed = internalreview.StructuralPreconditionPassed

func IsStructuralDesignEvidence(evidence string) bool {
	return internalreview.IsStructuralDesignEvidence(evidence)
}
