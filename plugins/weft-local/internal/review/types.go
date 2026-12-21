// Package review owns the SDLC review DTOs produced and consumed by the
// open-source weft-local plugin's design, plan, code, and acceptance
// review pipelines.
//
// The legacy parallel definitions in the
// soon-to-be-deleted internal gate package have been retired; this
// package is the single canonical home for Finding, OutOfScopeConcern,
// ReviewResult, Usage, Score, DeriveDisposition, Dimension, the
// severity-cap helpers, and the typed Pipeline contract.
//
// The cross-plugin wire shape is core/result.Result (an opaque
// envelope). ToCoreResult / FromCoreResult helpers serialize the rich
// review envelope into Result.Details (opaque to core) while still
// populating the neutral Passed / Reason / Violations fields the
// runner needs for orchestration.
package review

import (
	"encoding/json"
	"slices"
	"strings"

	coreresult "wefthq.dev/weft/core/result"
)

// Finding represents a single observation produced by a review gate.
// JSON tags are plugin-local serialization (SQLite findings_json column
// + opaque core/result.Result.Details payload), not a cross-plugin
// wire contract. The cloud plugin owns its own Finding shape.
type Finding struct {
	Severity       string             `json:"severity"`
	Category       string             `json:"category"`
	File           string             `json:"file,omitempty"`
	Line           int                `json:"line,omitempty"`
	Message        string             `json:"message"`
	Recommendation *string            `json:"recommendation,omitempty"`
	TaskID         string             `json:"task_id,omitempty"`
	Source         string             `json:"source,omitempty"`       // artifact or context (empty means artifact), or deterministic for plan seams
	ActionClass    string             `json:"action_class,omitempty"` // AUTO_FIX, HUMAN_DECISION, ESCALATE
	RuleID         string             `json:"rule_id,omitempty"`
	TargetAnchor   string             `json:"target_anchor,omitempty"`
	Remedy         *coreresult.Remedy `json:"remedy,omitempty"`
}

// RecommendationText returns the advice, or an empty string when it is absent.
func (f Finding) RecommendationText() string {
	if f.Recommendation == nil {
		return ""
	}
	return *f.Recommendation
}

// WithFindingRecommendations preserves the empty recommendation key used by
// existing local output paths. It copies the slice only when a key needs filling.
func WithFindingRecommendations(findings []Finding) []Finding {
	for i, finding := range findings {
		if finding.Recommendation == nil {
			out := slices.Clone(findings)
			for j := i; j < len(out); j++ {
				if out[j].Recommendation == nil {
					out[j].Recommendation = new("")
				}
			}
			return out
		}
	}
	return findings
}

// OutOfScopeConcern is a non-blocking observation reported by gates
// that emit structured "out-of-scope" channels alongside their primary
// findings. It is preserved as its own channel while consumers that only
// look at Findings continue to see synthesized INFO entries.
type OutOfScopeConcern struct {
	Area           string `json:"area"`
	Description    string `json:"description"`
	WhyNotAFinding string `json:"why_not_a_finding"`
}

// ReviewResult holds the aggregated outcome of running a review pipeline.
//
// Score, Disposition, and Summary are populated after all gates run.
// Usage is best-effort token telemetry surfaced by stochastic
// gates that route through a token-billed backend; pipeline gates
// leave it nil.
//
// Named "ReviewResult" (rather than the bare "Result" the legacy
// internal gate package used) so it does not collide with
// core/result.Result, the domain-neutral wire type introduced
// in an earlier consolidation.
type ReviewResult struct {
	Source string  `json:"source"`
	Score  float64 `json:"score"`
	// UnableToEvaluate is the inability flag. The zero value is false, which
	// is the historical meaning: a producer that has never heard of coverage
	// is a scored result, including a scored 0. Inability is the non-zero
	// value. omitempty keeps the baseline envelope byte-identical; a JSON
	// consumer tells a scored 0 (field absent, disposition NEEDS_REVISION)
	// from inability (field true, disposition UNABLE_TO_EVALUATE) without
	// seeing the Go error. Evaluated is the inverse, derived so call sites
	// cannot forget to set a default.
	UnableToEvaluate bool      `json:"unable_to_evaluate,omitempty"`
	Disposition      string    `json:"disposition"`
	Findings         []Finding `json:"findings"`
	// Unevaluated names each dimension excluded from the ratio and why.
	// Empty when the run did not opt into coverage accounting.
	Unevaluated []UnevaluatedDimension `json:"unevaluated,omitempty"`
	// UnknownSeverities names finding severities that were not canonical
	// after normalizing. Such a finding is priced fail-safe (most-severe
	// cost, or a blocking severity-cap score), never zero; this field is the
	// signal a consumer asserts on, so a map miss is distinguishable from a
	// legitimate zero-cost severity. Empty for canonical input.
	UnknownSeverities  []string            `json:"unknown_severities,omitempty"`
	OutOfScopeConcerns []OutOfScopeConcern `json:"out_of_scope_concerns,omitempty"`
	InScopeSummary     string              `json:"in_scope_summary,omitempty"`
	Summary            string              `json:"summary"`
	Usage              *Usage              `json:"usage,omitempty"`

	// SourceSHA is the hex-encoded SHA256 of the bytes the cloud
	// reviewer actually analyzed. Empty when the producer is local-only
	// (no cloud handoff so no provenance fingerprint) or when the
	// cloud is on an older version that does not emit source_sha
	// (rollout-window skew with new weft against an older
	// cloud plugin). The CLI / MCP review consumer surfaces an
	// informational warning for the empty-but-expected case and a
	// loud warning for the present-but-mismatched case. See
	// internal/cli/code_source_sha.go for the comparison logic.
	SourceSHA string `json:"source_sha,omitempty"`
}

// MarshalJSON keeps the required findings member an array for every producer,
// including zero values, decoded values and copies. The caller is not mutated.
func (r ReviewResult) MarshalJSON() ([]byte, error) {
	type wire ReviewResult
	if r.Findings == nil {
		r.Findings = []Finding{}
	}
	r.Findings = WithFindingRecommendations(r.Findings)
	return json.Marshal(wire(r))
}

// EffectiveSummary returns the in-scope summary when present and
// falls back to the legacy summary field for older cloud/local
// producers.
func (r *ReviewResult) EffectiveSummary() string {
	if r == nil {
		return ""
	}
	if strings.TrimSpace(r.InScopeSummary) != "" {
		return r.InScopeSummary
	}
	return r.Summary
}

// Evaluated reports whether this result is a scored verdict. It is the
// inverse of UnableToEvaluate so a zero-value ReviewResult — the value every
// producer that has never heard of coverage constructs — is evaluated.
func (r *ReviewResult) Evaluated() bool {
	if r == nil {
		return false
	}
	return !r.UnableToEvaluate
}

// Usage captures best-effort token telemetry returned by gates
// that run against a token-billed backend. All fields are optional;
// zero values are valid and indicate the underlying gate did not
// report usage. JSON tags are plugin-local serialization for SQLite
// findings_json columns and the core/result.Result.Details
// payload — they do not pin a cross-plugin wire shape.
type Usage struct {
	PromptTokens     int    `json:"prompt_tokens"`
	CompletionTokens int    `json:"completion_tokens"`
	TotalTokens      int    `json:"total_tokens"`
	Model            string `json:"model"`
}
