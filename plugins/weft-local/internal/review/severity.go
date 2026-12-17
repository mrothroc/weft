package review

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

func orderedSeverities() []string {
	names := slices.Collect(maps.Keys(SeverityCost))
	slices.SortFunc(names, func(a, b string) int {
		left, _ := SeverityCostOf(a)
		right, _ := SeverityCostOf(b)
		return cmp.Or(cmp.Compare(right, left), strings.Compare(a, b))
	})
	return names
}

// NormalizeSeverity applies the canonical severity normalization mechanic:
// trim surrounding whitespace, then uppercase.
func NormalizeSeverity(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// IsScopedBlockingSeverity is the release-scoped code review veto.
func IsScopedBlockingSeverity(severity string) bool {
	switch NormalizeSeverity(severity) {
	case "CRITICAL", "HIGH":
		return true
	default:
		return false
	}
}

// SeverityCostOf is the single place SeverityCost is indexed by a severity.
// It normalizes first (trim + uppercase) and reports the map miss with
// known=false so a non-canonical or unknown severity is distinguishable from a
// legitimate zero-cost one. Every other lookup of the cost table must go
// through this helper; the severity-lookup guard test enforces that.
//
// severity-cost-lookup
func SeverityCostOf(severity string) (cost float64, known bool) {
	cost, known = SeverityCost[NormalizeSeverity(severity)]
	return cost, known
}

// IsBlockingSeverity is the canonical severity-only blocking predicate under
// the fail-open-on-INFO rule: a normalized severity blocks unless it is INFO.
// Empty and unknown severities block, fail-safe.
//
// the R3 E3 design-section adjudication (PR #616): runtimegates.hasBlocking now
// routes through this predicate. Callers with E1-locked divergent policies
// keep their policy but share normalized mechanics where applicable:
// release_shipped keeps a deliberately distinct WARNING+INFO-advisory policy
// via NormalizeSeverity; design keeps the CRITICAL+Completeness veto with
// case-insensitive category matching; the IsBlockingFinding matrix is
// unchanged.
func IsBlockingSeverity(s string) bool {
	return NormalizeSeverity(s) != "INFO"
}

// IsBlockingFinding returns true when a review finding with the given severity
// and action_class (also called policy_action depending on caller) must block a
// release/design/code transition.
//
// The matrix is intentionally simple and shared between the train summary
// counter (plugins/weft-local/handlers_deps.go) and review response formatting
// paths. Relocating the rule here keeps the plugin as the canonical owner of
// review finding policy.
//
// Inputs are upper-cased and trimmed so callers do not need to normalize
// before invoking — the wire format is conventionally upper-case but
// older payloads and human-authored fixtures sometimes leak mixed case
// or surrounding whitespace.
//
// Rules (any-of):
//
//   - actionClass == ESCALATE        → blocking
//   - actionClass == HUMAN_DECISION  → blocking
//   - severity    == CRITICAL        → blocking
//   - severity    == HIGH            → blocking
//
// All other combinations are advisory (non-blocking). MEDIUM/WARNING,
// LOW, and INFO findings never block unless their action_class promotes
// them to ESCALATE / HUMAN_DECISION.
func IsBlockingFinding(severity, actionClass string) bool {
	action := NormalizeSeverity(actionClass)
	if action == "ESCALATE" || action == "HUMAN_DECISION" {
		return true
	}
	switch NormalizeSeverity(severity) {
	case "CRITICAL", "HIGH":
		return true
	default:
		return false
	}
}
