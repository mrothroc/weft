package design

import (
	"context"
	"fmt"
	"sort"
	"strings"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

var sensitiveAssetSignals = []string{
	"pii",
	"ssn",
	"social security number",
	"credit card",
	"debit card",
	"card number",
	"secret",
	"credential",
	"password",
	"api key",
	"private key",
	"access token",
	"auth token",
}

var insecureDispositionSignals = []string{
	"plaintext",
	"cleartext",
	"unencrypted",
	"world-readable",
	"publicly readable",
	"public bucket",
	"public s3",
	"hardcoded",
	"hard-coded",
	"embedded credential",
	"tls disabled",
	"no tls",
	"no encryption",
	"encryption disabled",
	"without encryption",
	"exposed",
}

var insecureDispositionNegations = []string{
	"no",
	"not",
	"without",
	"never",
	"avoid",
	"prevent",
	"disallow",
	"prohibit",
}

// securityDimension is the DesignDimension name this gate judges. It is a
// package constant so the dimension literal appears once.
const securityDimension = "Security"

// noSecurityFindingReason is the run-scoped coverage reason Check records when
// the heuristic emitted nothing. A keyword floor that found nothing has NOT
// evaluated security, and inability to evaluate is not a PASS
// (KB fd12fc07), so the dimension is excluded from both numerator and
// denominator on a clean pass. It can lower a score; it never adds free credit.
// The value lives beside the other coverage reasons in the review package so
// every unevaluated dimension's reason is declared in one place.
const noSecurityFindingReason = gate.ReasonNoSecurityFinding

// SecurityHeuristicGate provides a deterministic floor for local security review.
// It is not a substitute for broader reviewer recall. Requiring both a
// sensitive-asset signal and an insecure-disposition signal avoids firing on
// designs that describe security controls correctly.
type SecurityHeuristicGate struct {
	// lastReason is the run-scoped coverage reason for the Security dimension,
	// written by Check and read by ReasonFor on the same run. It follows the
	// KBConstraintGate pattern: "" means the dimension was judged (a finding
	// was emitted), a non-empty value means it was not.
	//
	// Concurrency: Not shared across runs. Every production call site builds
	// fresh gates per run (NewDesignReviewPipeline constructs them from
	// DesignReviewGateFactories each call; handlers_design.go and
	// reviewadapter/design.go both call it per review, and
	// gateprovider.AggregateJSONGateFactory's run() constructs every gate
	// per Check). A gate instance must not be reused across concurrent Run
	// calls; if a caller ever does, this field races.
	lastReason string
}

// NewSecurityHeuristicGate creates a new SecurityHeuristicGate. lastReason is
// initialised to the non-empty (not-evaluated) value so ReasonFor read before
// Check fails closed, exactly as KBConstraintGate does.
func NewSecurityHeuristicGate() *SecurityHeuristicGate {
	return &SecurityHeuristicGate{lastReason: noSecurityFindingReason}
}

// Name returns the human-readable identifier for this gate.
func (g *SecurityHeuristicGate) Name() string {
	return "SecurityHeuristicGate"
}

// DeclaredCategories opts the design pipeline into coverage accounting for the
// categories Check can emit. It MUST list every category literal Check emits:
// a category emitted but not declared is invisible to the emitted-vs-declared
// guard in the facade package, and a declared category that is not a
// DesignDimension name is refused by that guard by name.
func (g *SecurityHeuristicGate) DeclaredCategories() []string {
	return []string{securityDimension}
}

// ReasonFor reports the reason recorded by the most recent Check for the
// Security dimension. Empty means the dimension was judged (a finding was
// emitted); non-empty means the heuristic ran and found nothing, so the
// dimension is excluded from the ratio and named on the review result. Any
// other dimension name returns "": this gate judges only Security.
func (g *SecurityHeuristicGate) ReasonFor(dimensionName string) string {
	if dimensionName != securityDimension {
		return ""
	}
	return g.lastReason
}

// Check scans all design section values for severe sensitive-data exposure.
func (g *SecurityHeuristicGate) Check(_ context.Context, input DesignInput) ([]gate.Finding, error) {
	// Reset per run; a finding will leave it empty (judged).
	g.lastReason = noSecurityFindingReason

	text := flattenDesignText(input.Document)
	if !containsAnyWholeSignal(text, sensitiveAssetSignals) || !containsAnyUnnegatedSignal(text, insecureDispositionSignals) {
		// Heuristic found nothing: security was not evaluated. lastReason stays
		// non-empty so coverage accounting excludes the dimension entirely.
		return nil, nil
	}

	// A finding means the dimension was judged, so it participates in the score.
	g.lastReason = ""

	return []gate.Finding{
		{
			Severity:       "CRITICAL",
			Category:       securityDimension,
			ActionClass:    workflow.ActionAutoFix,
			Message:        "Design exposes sensitive data through insecure storage, transport, or credential handling.",
			Recommendation: new("Use encryption at rest and in transit, private access controls, and remove hardcoded credentials."),
		},
	}, nil
}

func flattenDesignText(document map[string]interface{}) string {
	var b strings.Builder
	keys := make([]string, 0, len(document))
	for key := range document {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		appendFlattenedValue(&b, document[key])
	}
	return strings.ToLower(b.String())
}

func appendFlattenedValue(b *strings.Builder, value interface{}) {
	switch v := value.(type) {
	case nil:
		return
	case string:
		b.WriteByte(' ')
		b.WriteString(v)
	case map[string]interface{}:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			appendFlattenedValue(b, v[key])
		}
	case []interface{}:
		for _, child := range v {
			appendFlattenedValue(b, child)
		}
	default:
		b.WriteByte(' ')
		fmt.Fprintf(b, "%v", v)
	}
}

func containsAnyWholeSignal(text string, signals []string) bool {
	for _, signal := range signals {
		if containsWholeSignal(text, signal) {
			return true
		}
	}
	return false
}

func containsAnyUnnegatedSignal(text string, signals []string) bool {
	for _, signal := range signals {
		if containsUnnegatedSignal(text, signal) {
			return true
		}
	}
	return false
}

func containsWholeSignal(text, signal string) bool {
	for start := 0; start <= len(text); {
		idx := strings.Index(text[start:], signal)
		if idx == -1 {
			return false
		}
		matchStart := start + idx
		matchEnd := matchStart + len(signal)
		if hasSignalBoundary(text, matchStart, matchEnd) {
			return true
		}
		start = matchStart + 1
	}
	return false
}

func containsUnnegatedSignal(text, signal string) bool {
	for start := 0; start <= len(text); {
		idx := strings.Index(text[start:], signal)
		if idx == -1 {
			return false
		}
		matchStart := start + idx
		matchEnd := matchStart + len(signal)
		if hasSignalBoundary(text, matchStart, matchEnd) && !hasPrecedingNegation(text, matchStart) {
			return true
		}
		start = matchStart + 1
	}
	return false
}

func hasSignalBoundary(text string, start, end int) bool {
	beforeOK := start == 0 || !isASCIIAlnum(text[start-1])
	afterOK := end == len(text) || !isASCIIAlnum(text[end])
	return beforeOK && afterOK
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

func hasPrecedingNegation(text string, matchStart int) bool {
	windowStart := matchStart - 24
	if windowStart < 0 {
		windowStart = 0
	}
	tokens := strings.FieldsFunc(text[windowStart:matchStart], func(r rune) bool {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		return !isAlnum
	})
	if len(tokens) > 3 {
		tokens = tokens[len(tokens)-3:]
	}
	for _, token := range tokens {
		for _, negation := range insecureDispositionNegations {
			if token == negation {
				return true
			}
		}
	}
	return false
}

// Compile-time assertion that SecurityHeuristicGate implements gate.Gate[DesignInput].
var _ gate.Gate[DesignInput] = (*SecurityHeuristicGate)(nil)
