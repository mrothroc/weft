package review_test

import (
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// fullyPopulatedReviewResult builds a ReviewResult with every field set
// to a distinct non-zero value. Used by the round-trip tests to guard
// against drop-on-the-wire regressions.
func fullyPopulatedReviewResult() review.ReviewResult {
	return review.ReviewResult{
		Source:      "local",
		Score:       82.5,
		Disposition: review.DispositionApproved,
		Findings: []review.Finding{
			{
				Severity:       "MEDIUM",
				Category:       "Trade-off Analysis",
				File:           "design.md",
				Line:           42,
				Message:        "missing alternatives",
				Recommendation: new("Add alternatives_considered"),
				TaskID:         "task-123",
				Source:         "artifact",
				ActionClass:    "AUTO_FIX",
			},
			{
				Severity:       "HIGH",
				Category:       "Completeness",
				Message:        "missing required section",
				Recommendation: new("Add the section"),
				ActionClass:    "HUMAN_DECISION",
			},
		},
		OutOfScopeConcerns: []review.OutOfScopeConcern{
			{
				Area:           "performance",
				Description:    "no cache eviction strategy",
				WhyNotAFinding: "out of declared scope",
			},
		},
		InScopeSummary:    "design covers stated scope; cache strategy out of scope",
		UnknownSeverities: []string{"WARNING"},
		Summary:           "2 findings: 1 high, 1 medium. Score: 82.5. APPROVED",
		Usage: &review.Usage{
			PromptTokens:     1000,
			CompletionTokens: 500,
			TotalTokens:      1500,
			Model:            "claude-sonnet-4.5",
		},
	}
}

// TestReviewResult_RoundTripJSON proves a fully populated ReviewResult
// survives JSON encode/decode without losing any field.
func TestReviewResult_RoundTripJSON(t *testing.T) {
	original := fullyPopulatedReviewResult()

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped review.ReviewResult
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

// TestFinding_RoundTripJSON proves a fully populated Finding survives
// JSON encode/decode without losing any field.
func TestFinding_RoundTripJSON(t *testing.T) {
	original := review.Finding{
		Severity:       "CRITICAL",
		Category:       "Completeness",
		File:           "design.md",
		Line:           7,
		Message:        "missing required section",
		Recommendation: new("Add the section"),
		TaskID:         "task-7",
		Source:         "context",
		ActionClass:    "ESCALATE",
		Remedy:         &coreresult.Remedy{Command: "weft designs review --task-id task-7", RequiredAuthority: coreresult.AuthorityAgent},
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped review.Finding
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

// TestUsage_RoundTripJSON proves a fully populated Usage survives JSON
// encode/decode without losing any field.
func TestUsage_RoundTripJSON(t *testing.T) {
	original := review.Usage{
		PromptTokens:     1234,
		CompletionTokens: 567,
		TotalTokens:      1801,
		Model:            "gpt-5",
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped review.Usage
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

// TestOutOfScopeConcern_RoundTripJSON proves an OutOfScopeConcern
// survives JSON encode/decode without losing any field.
func TestOutOfScopeConcern_RoundTripJSON(t *testing.T) {
	original := review.OutOfScopeConcern{
		Area:           "ops",
		Description:    "no rollback procedure",
		WhyNotAFinding: "out of declared scope for this design",
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped review.OutOfScopeConcern
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

// TestEffectiveSummary covers the three branches: nil receiver returns
// "" without panic, populated InScopeSummary wins over Summary, and
// empty-or-whitespace InScopeSummary falls through to Summary.
func TestEffectiveSummary(t *testing.T) {
	t.Run("nil receiver", func(t *testing.T) {
		var r *review.ReviewResult
		if got := r.EffectiveSummary(); got != "" {
			t.Errorf("nil receiver: got %q, want empty string", got)
		}
	})

	t.Run("InScopeSummary preferred", func(t *testing.T) {
		r := &review.ReviewResult{
			InScopeSummary: "in-scope wins",
			Summary:        "legacy fallback",
		}
		if got := r.EffectiveSummary(); got != "in-scope wins" {
			t.Errorf("got %q, want %q", got, "in-scope wins")
		}
	})

	t.Run("whitespace-only InScopeSummary falls back", func(t *testing.T) {
		r := &review.ReviewResult{
			InScopeSummary: "   ",
			Summary:        "legacy fallback",
		}
		if got := r.EffectiveSummary(); got != "legacy fallback" {
			t.Errorf("got %q, want %q", got, "legacy fallback")
		}
	})

	t.Run("empty InScopeSummary falls back", func(t *testing.T) {
		r := &review.ReviewResult{Summary: "legacy fallback"}
		if got := r.EffectiveSummary(); got != "legacy fallback" {
			t.Errorf("got %q, want %q", got, "legacy fallback")
		}
	})
}

// TestScore_BasicWeighted covers weighted scoring: zero findings → 100,
// one CRITICAL in single dimension with weight 1.0 → 0, half-penalty
// finding → 50.
func TestScore_BasicWeighted(t *testing.T) {
	dims := []review.Dimension{{Name: "Completeness", Weight: 1.0}}

	if got := review.Score(nil, dims); !floatsEqual(got, 100) {
		t.Errorf("zero findings: got %v, want 100", got)
	}

	criticalFindings := []review.Finding{{Severity: "CRITICAL", Category: "Completeness"}}
	if got := review.Score(criticalFindings, dims); !floatsEqual(got, 0) {
		t.Errorf("one CRITICAL: got %v, want 0", got)
	}

	mediumFindings := []review.Finding{{Severity: "MEDIUM", Category: "Completeness"}}
	if got := review.Score(mediumFindings, dims); !floatsEqual(got, 50) {
		t.Errorf("one MEDIUM: got %v, want 50", got)
	}
}

// TestScore_SeverityCapMode covers the count-cap branch: any
// CRITICAL/HIGH triggers the blocking score, MEDIUM counts as 3
// advisory points, LOW counts as 1, and INFO is ignored.
func TestScore_SeverityCapMode(t *testing.T) {
	dims := []review.Dimension{{Name: "Plan Review", Weight: 1.0, Mode: review.ScoreModeSeverityCap}}

	if got := review.Score(nil, dims); !floatsEqual(got, 0) {
		t.Errorf("severity-cap zero findings: got %v, want 0", got)
	}

	cases := []struct {
		name     string
		findings []review.Finding
		want     float64
	}{
		{
			name:     "single CRITICAL blocks",
			findings: []review.Finding{{Severity: "CRITICAL", Category: "Plan Review"}},
			want:     review.SeverityCapBlockingScore,
		},
		{
			name:     "single HIGH blocks",
			findings: []review.Finding{{Severity: "HIGH", Category: "Plan Review"}},
			want:     review.SeverityCapBlockingScore,
		},
		{
			name: "two MEDIUM and one LOW count as 7",
			findings: []review.Finding{
				{Severity: "MEDIUM"},
				{Severity: "MEDIUM"},
				{Severity: "LOW"},
			},
			want: 7,
		},
		{
			name:     "INFO ignored",
			findings: []review.Finding{{Severity: "INFO"}, {Severity: "INFO"}},
			want:     0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := review.Score(tc.findings, dims); !floatsEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

// TestDeriveDisposition_NormalThreshold covers the standard >= path using
// ScoringPolicyFromThreshold (the successor to the deprecated DeriveDisposition).
func TestDeriveDisposition_NormalThreshold(t *testing.T) {
	policy := review.ScoringPolicyFromThreshold(70.0)
	if got := review.DeriveDispositionWithPolicy(70.0, policy); got != review.DispositionApproved {
		t.Errorf("score == threshold: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(85.0, policy); got != review.DispositionApproved {
		t.Errorf("score > threshold: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(69.9, policy); got != review.DispositionNeedsRevision {
		t.Errorf("score < threshold: got %q, want NEEDS_REVISION", got)
	}
}

// TestDeriveDisposition_SeverityCapThreshold covers the inverted <= path
// for thresholds in (1, 24] (the count-cap regime) using ScoringPolicyFromThreshold.
func TestDeriveDisposition_SeverityCapThreshold(t *testing.T) {
	threshold := 3.0
	policy := review.ScoringPolicyFromThreshold(threshold)
	if got := review.DeriveDispositionWithPolicy(0, policy); got != review.DispositionApproved {
		t.Errorf("zero findings: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(3, policy); got != review.DispositionApproved {
		t.Errorf("score == threshold: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(4, policy); got != review.DispositionNeedsRevision {
		t.Errorf("score > threshold: got %q, want NEEDS_REVISION", got)
	}
	if got := review.DeriveDispositionWithPolicy(review.SeverityCapBlockingScore, policy); got != review.DispositionNeedsRevision {
		t.Errorf("blocking score: got %q, want NEEDS_REVISION", got)
	}
}

// TestToCoreResult_FromCoreResult_RoundTrip proves the full wire
// round-trip is lossless: ReviewResult → coreresult.Result → JSON →
// coreresult.Result → ReviewResult equals original.
func TestToCoreResult_FromCoreResult_RoundTrip(t *testing.T) {
	original := fullyPopulatedReviewResult()

	cr, err := review.ToCoreResult(original, "design-review")
	if err != nil {
		t.Fatalf("ToCoreResult: %v", err)
	}

	// Marshal/unmarshal the wire form to prove it survives transport.
	wire, err := json.Marshal(cr)
	if err != nil {
		t.Fatalf("marshal coreresult: %v", err)
	}
	var crBack coreresult.Result
	if err := json.Unmarshal(wire, &crBack); err != nil {
		t.Fatalf("unmarshal coreresult: %v", err)
	}

	got, err := review.FromCoreResult(crBack)
	if err != nil {
		t.Fatalf("FromCoreResult: %v", err)
	}

	if !reflect.DeepEqual(got, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", got, original)
	}
}

// TestToCoreResult_PassedDispositionMapping locks the contract:
// APPROVED → Passed=true; anything else → Passed=false.
func TestToCoreResult_PassedDispositionMapping(t *testing.T) {
	cases := []struct {
		disposition string
		wantPassed  bool
	}{
		{review.DispositionApproved, true},
		{review.DispositionNeedsRevision, false},
		{"", false},
		{"unknown-other", false},
	}
	for _, tc := range cases {
		t.Run(tc.disposition, func(t *testing.T) {
			cr, err := review.ToCoreResult(review.ReviewResult{Disposition: tc.disposition}, "g")
			if err != nil {
				t.Fatalf("ToCoreResult: %v", err)
			}
			if cr.Passed != tc.wantPassed {
				t.Errorf("disposition %q: got Passed=%v, want %v", tc.disposition, cr.Passed, tc.wantPassed)
			}
		})
	}
}

// TestToCoreResult_ViolationsDerivedFromFindings asserts the neutral
// Violation carries exactly {Type, Description, Severity} per Finding,
// and confirms ActionClass/Source/File/Line/TaskID/Recommendation are
// NOT propagated to the neutral type (those fields ride only in
// Details by the neutrality contract).
func TestToCoreResult_ViolationsDerivedFromFindings(t *testing.T) {
	rr := review.ReviewResult{
		Disposition: review.DispositionNeedsRevision,
		Findings: []review.Finding{
			{
				Severity:       "CRITICAL",
				Category:       "Completeness",
				File:           "design.md",
				Line:           1,
				Message:        "missing section",
				Recommendation: new("add it"),
				TaskID:         "task-1",
				Source:         "artifact",
				ActionClass:    "AUTO_FIX",
			},
		},
	}

	cr, err := review.ToCoreResult(rr, "design-review")
	if err != nil {
		t.Fatalf("ToCoreResult: %v", err)
	}

	if len(cr.Violations) != 1 {
		t.Fatalf("violations: got %d, want 1", len(cr.Violations))
	}
	v := cr.Violations[0]
	want := coreresult.Violation{
		Type:        "Completeness",
		Description: "missing section",
		Severity:    "CRITICAL",
	}
	if !reflect.DeepEqual(v, want) {
		t.Errorf("violation mismatch:\n got:  %#v\n want: %#v", v, want)
	}

	// Reflect-based field-set check on the neutral Violation. If a later
	// change ever (mistakenly) re-introduces ActionClass on the neutral
	// type, this test surfaces it.
	got := fieldNames(reflect.TypeOf(coreresult.Violation{}))
	sort.Strings(got)
	expected := []string{"Description", "Remedy", "Severity", "Type"}
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("coreresult.Violation field set drift: got %v, want %v", got, expected)
	}
}

func TestToCoreResult_CLIBaselineEnvelope(t *testing.T) {
	rr := review.ReviewResult{
		Source:      "local",
		Score:       82.5,
		Disposition: review.DispositionNeedsRevision,
		Findings: []review.Finding{
			{
				Severity:       "CRITICAL",
				Category:       "Completeness",
				Message:        "Missing problem_analysis",
				Recommendation: new("Add a problem_analysis section"),
				ActionClass:    "HUMAN_DECISION",
			},
			{
				Severity:       "MEDIUM",
				Category:       "Code Quality",
				Message:        "TODO comment",
				Recommendation: new("Resolve TODO"),
				ActionClass:    "AUTO_FIX",
			},
		},
	}

	cr, err := review.ToCoreResult(rr, "local-design-review")
	if err != nil {
		t.Fatalf("ToCoreResult: %v", err)
	}
	if cr.Passed {
		t.Fatal("Passed = true, want false for NEEDS_REVISION")
	}
	if cr.GateName != "local-design-review" {
		t.Fatalf("GateName = %q, want local-design-review", cr.GateName)
	}
	if cr.Reason != "" {
		t.Fatalf("Reason = %q, want empty string", cr.Reason)
	}
	wantViolations := []coreresult.Violation{
		{Type: "Completeness", Description: "Missing problem_analysis", Severity: "CRITICAL"},
		{Type: "Code Quality", Description: "TODO comment", Severity: "MEDIUM"},
	}
	if !reflect.DeepEqual(cr.Violations, wantViolations) {
		t.Errorf("violations mismatch:\n got:  %#v\n want: %#v", cr.Violations, wantViolations)
	}
	const wantDetails = `{"source":"local","score":82.5,"disposition":"NEEDS_REVISION","findings":[{"severity":"CRITICAL","category":"Completeness","message":"Missing problem_analysis","recommendation":"Add a problem_analysis section","action_class":"HUMAN_DECISION"},{"severity":"MEDIUM","category":"Code Quality","message":"TODO comment","recommendation":"Resolve TODO","action_class":"AUTO_FIX"}],"summary":""}`
	if string(cr.Details) != wantDetails {
		t.Errorf("Details mismatch:\n got:  %s\n want: %s", string(cr.Details), wantDetails)
	}
}

// TestToCoreResult_RequiresGateName guards against silently producing a
// nameless Result.
func TestToCoreResult_RequiresGateName(t *testing.T) {
	if _, err := review.ToCoreResult(review.ReviewResult{}, ""); err == nil {
		t.Error("expected error when gateName is empty, got nil")
	}
}

// TestFromCoreResult_ErrorOnEmptyDetails proves a malformed envelope
// (no Details payload) surfaces as an error rather than silently
// degrading to a zero ReviewResult.
func TestFromCoreResult_ErrorOnEmptyDetails(t *testing.T) {
	if _, err := review.FromCoreResult(coreresult.Result{Passed: true, GateName: "g"}); err == nil {
		t.Error("expected error when Details is empty, got nil")
	}
}

// TestFromCoreResult_ErrorOnInvalidDetails covers the malformed-JSON
// branch.
func TestFromCoreResult_ErrorOnInvalidDetails(t *testing.T) {
	cr := coreresult.Result{
		GateName: "g",
		Details:  []byte("not-json"),
	}
	if _, err := review.FromCoreResult(cr); err == nil {
		t.Error("expected error when Details is invalid JSON, got nil")
	}
}

// TestReviewResult_FieldSet locks the canonical field set for
// ReviewResult. Adding/removing fields here is a deliberate breaking
// change and should land alongside an explicit test update.
//
// SourceSHA was added so cloud-routed reviews can carry the cloud-side
// provenance fingerprint through to the CLI / MCP layer for the
// stale-snapshot defensive check. The field is `omitempty` on the wire
// so older producers stay compatible.
func TestReviewResult_FieldSet(t *testing.T) {
	expected := []string{
		"Disposition", "Findings", "InScopeSummary", "OutOfScopeConcerns",
		"Score", "Source", "SourceSHA", "Summary", "UnableToEvaluate", "Unevaluated", "UnknownSeverities", "Usage",
	}
	got := fieldNames(reflect.TypeOf(review.ReviewResult{}))
	sort.Strings(got)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("ReviewResult field set drift:\n got:  %v\n want: %v", got, expected)
	}
}

// TestFinding_FieldSet locks the canonical field set for Finding.
func TestFinding_FieldSet(t *testing.T) {
	expected := []string{
		"ActionClass", "Category", "File", "Line", "Message",
		"Recommendation", "Remedy", "RuleID", "Severity", "Source", "TargetAnchor", "TaskID",
	}
	got := fieldNames(reflect.TypeOf(review.Finding{}))
	sort.Strings(got)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("Finding field set drift:\n got:  %v\n want: %v", got, expected)
	}
}

// TestUsage_FieldSet locks the canonical field set for Usage.
func TestUsage_FieldSet(t *testing.T) {
	expected := []string{"CompletionTokens", "Model", "PromptTokens", "TotalTokens"}
	got := fieldNames(reflect.TypeOf(review.Usage{}))
	sort.Strings(got)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("Usage field set drift:\n got:  %v\n want: %v", got, expected)
	}
}

// TestOutOfScopeConcern_FieldSet locks the canonical field set for
// OutOfScopeConcern.
func TestOutOfScopeConcern_FieldSet(t *testing.T) {
	expected := []string{"Area", "Description", "WhyNotAFinding"}
	got := fieldNames(reflect.TypeOf(review.OutOfScopeConcern{}))
	sort.Strings(got)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("OutOfScopeConcern field set drift:\n got:  %v\n want: %v", got, expected)
	}
}

// TestDimension_FieldSet locks the canonical field set for Dimension —
// review owns Dimension to keep Score self-contained.
func TestDimension_FieldSet(t *testing.T) {
	expected := []string{"Mode", "Name", "Weight"}
	got := fieldNames(reflect.TypeOf(review.Dimension{}))
	sort.Strings(got)
	if !reflect.DeepEqual(got, expected) {
		t.Errorf("Dimension field set drift:\n got:  %v\n want: %v", got, expected)
	}
}

// floatsEqual returns true when two floats are within 1e-9. Used for
// scoring assertions where exact equality is fine but I want to read
// `floatsEqual(got, 70)` rather than `math.Abs(got-70) < epsilon` at
// every call site.
func floatsEqual(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

// fieldNames returns the exported-field names of the given struct
// type. Used by the *_FieldSet drift guards.
func fieldNames(t reflect.Type) []string {
	if t.Kind() != reflect.Struct {
		panic("fieldNames: not a struct: " + t.Kind().String())
	}
	names := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		names = append(names, t.Field(i).Name)
	}
	return names
}

// --- ScoringPolicy and DeriveDispositionWithPolicy tests ---

func TestScoringPolicyFromDimensions_WeightedQuality(t *testing.T) {
	dims := []review.Dimension{
		{Name: "Quality", Weight: 1.0},
	}
	policy := review.ScoringPolicyFromDimensions(dims, 70.0)
	if policy.Mode != review.ScoreModeWeightedQuality {
		t.Errorf("Mode = %q, want %q (empty = weighted quality)", policy.Mode, review.ScoreModeWeightedQuality)
	}
	if policy.Threshold != 70.0 {
		t.Errorf("Threshold = %v, want 70.0", policy.Threshold)
	}
}

func TestScoringPolicyFromDimensions_NormalizedWeightedThreshold(t *testing.T) {
	dims := []review.Dimension{
		{Name: "Quality", Weight: 1.0},
	}
	policy := review.ScoringPolicyFromDimensions(dims, 0.70)
	if policy.Mode != review.ScoreModeWeightedQuality {
		t.Errorf("Mode = %q, want weighted quality", policy.Mode)
	}
	if policy.Threshold != 70.0 {
		t.Fatalf("Threshold = %v, want normalized 70.0", policy.Threshold)
	}
	if got := review.DeriveDispositionWithPolicy(65.0, policy); got != review.DispositionNeedsRevision {
		t.Fatalf("score 65 with YAML threshold 0.70 = %q, want NEEDS_REVISION", got)
	}
}

func TestScoringPolicyFromDimensions_SeverityCap(t *testing.T) {
	dims := []review.Dimension{
		{Name: "Quality", Weight: 1.0, Mode: review.ScoreModeSeverityCap},
	}
	policy := review.ScoringPolicyFromDimensions(dims, 5.0)
	if policy.Mode != review.ScoreModeSeverityCap {
		t.Errorf("Mode = %q, want %q", policy.Mode, review.ScoreModeSeverityCap)
	}
	if policy.Threshold != 5.0 {
		t.Errorf("Threshold = %v, want 5.0", policy.Threshold)
	}
}

func TestDeriveDispositionWithPolicy_WeightedQuality(t *testing.T) {
	policy := review.ScoringPolicy{Mode: review.ScoreModeWeightedQuality, Threshold: 70.0}

	if got := review.DeriveDispositionWithPolicy(80.0, policy); got != review.DispositionApproved {
		t.Errorf("score=80 >= threshold=70: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(70.0, policy); got != review.DispositionApproved {
		t.Errorf("score=70 == threshold=70: got %q, want APPROVED (boundary inclusive)", got)
	}
	if got := review.DeriveDispositionWithPolicy(69.9, policy); got != review.DispositionNeedsRevision {
		t.Errorf("score=69.9 < threshold=70: got %q, want NEEDS_REVISION", got)
	}
}

func TestDeriveDispositionWithPolicy_SeverityCap(t *testing.T) {
	policy := review.ScoringPolicy{Mode: review.ScoreModeSeverityCap, Threshold: 5.0}

	if got := review.DeriveDispositionWithPolicy(0.0, policy); got != review.DispositionApproved {
		t.Errorf("score=0 <= threshold=5: got %q, want APPROVED", got)
	}
	if got := review.DeriveDispositionWithPolicy(5.0, policy); got != review.DispositionApproved {
		t.Errorf("score=5 == threshold=5: got %q, want APPROVED (boundary inclusive)", got)
	}
	if got := review.DeriveDispositionWithPolicy(6.0, policy); got != review.DispositionNeedsRevision {
		t.Errorf("score=6 > threshold=5: got %q, want NEEDS_REVISION", got)
	}
	// CRITICAL/HIGH produces SeverityCapBlockingScore — always rejected.
	if got := review.DeriveDispositionWithPolicy(review.SeverityCapBlockingScore, policy); got != review.DispositionNeedsRevision {
		t.Errorf("blocking score: got %q, want NEEDS_REVISION", got)
	}
}

func TestPipeline_ScoringPolicyDerivedFromDimensions(t *testing.T) {
	// Pipeline with a severity-cap dimension should reject a single HIGH finding
	// even with a threshold of 5 (HIGH produces SeverityCapBlockingScore >> 5).
	ctx := t.Context()
	p := review.NewPipeline[struct{}](
		"local",
		[]review.Dimension{{Name: "Quality", Weight: 1.0, Mode: review.ScoreModeSeverityCap}},
		5.0, // advisory cap: approve when advisory score <= 5
		&fakeGate{name: "g1", findings: []review.Finding{
			{Severity: "HIGH", Category: "Quality", Message: "blocking"},
		}},
	)
	rr, err := p.Run(ctx, struct{}{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if rr.Disposition != review.DispositionNeedsRevision {
		t.Errorf("Disposition = %q, want NEEDS_REVISION (HIGH in severity-cap mode)", rr.Disposition)
	}
}

// Both producer versions must retain token usage without retaining supplier cost.
func TestUsage_PublicCloudFrames(t *testing.T) {
	for _, extra := range []string{"", `,"cost_usd":9.87,"cost_known":true`} {
		t.Run(extra, func(t *testing.T) {
			var usage review.Usage
			if err := json.Unmarshal([]byte(`{"prompt_tokens":12,"completion_tokens":3,"total_tokens":15,"model":"review-model"`+extra+`}`), &usage); err != nil {
				t.Fatal(err)
			}
			want := review.Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15, Model: "review-model"}
			encoded, err := json.Marshal(usage)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatal(err)
			}
			if len(fields) != 4 {
				t.Errorf("public usage fields = %s, want only four token/model fields", encoded)
			}
			if !reflect.DeepEqual(usage, want) {
				t.Errorf("usage = %+v, want %+v", usage, want)
			}
		})
	}
}
