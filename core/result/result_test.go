package result_test

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/core/result"
)

func TestResult_RoundTripJSON_MinimalPassed(t *testing.T) {
	original := result.Result{
		Passed:   true,
		GateName: "structural-coverage",
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	got := string(encoded)
	for _, field := range []string{`"reason"`, `"violations"`, `"details"`} {
		if strings.Contains(got, field) {
			t.Errorf("expected %s to be omitted from JSON, got: %s", field, got)
		}
	}
	for _, field := range []string{`"passed":true`, `"gate_name":"structural-coverage"`} {
		if !strings.Contains(got, field) {
			t.Errorf("expected JSON to contain %s, got: %s", field, got)
		}
	}

	var roundTripped result.Result
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

func TestResult_RoundTripJSON_FullyPopulated(t *testing.T) {
	details := json.RawMessage(`{"plugin_field":"value","nested":{"x":1}}`)
	original := result.Result{
		Passed:   false,
		GateName: "kb-constraint",
		Reason:   "two constraints unaddressed",
		Violations: []result.Violation{
			{
				Type:        "completeness",
				Description: "missing constraint A",
				Severity:    "HIGH",
			},
			{
				Type:        "consistency",
				Description: "constraint B contradicts decision X",
				Severity:    "CRITICAL",
			},
		},
		Details: details,
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped result.Result
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if roundTripped.Passed != original.Passed {
		t.Errorf("Passed mismatch: got %v want %v", roundTripped.Passed, original.Passed)
	}
	if roundTripped.GateName != original.GateName {
		t.Errorf("GateName mismatch: got %q want %q", roundTripped.GateName, original.GateName)
	}
	if roundTripped.Reason != original.Reason {
		t.Errorf("Reason mismatch: got %q want %q", roundTripped.Reason, original.Reason)
	}
	if !reflect.DeepEqual(roundTripped.Violations, original.Violations) {
		t.Errorf("Violations mismatch:\n got:  %#v\n want: %#v", roundTripped.Violations, original.Violations)
	}
	assertJSONEqual(t, roundTripped.Details, original.Details)
}

type reviewResultFixture struct {
	Source             string                     `json:"source"`
	Score              float64                    `json:"score"`
	Disposition        string                     `json:"disposition"`
	Findings           []reviewFindingFixture     `json:"findings"`
	OutOfScopeConcerns []reviewOOSConcernFixture  `json:"out_of_scope_concerns,omitempty"`
	InScopeSummary     string                     `json:"in_scope_summary,omitempty"`
	Summary            string                     `json:"summary"`
	Usage              *reviewUsageFixture        `json:"usage,omitempty"`
	Audit              reviewAuditMetadataFixture `json:"audit"`
}

type reviewFindingFixture struct {
	Severity       string `json:"severity"`
	Category       string `json:"category"`
	File           string `json:"file,omitempty"`
	Line           int    `json:"line,omitempty"`
	Message        string `json:"message"`
	Recommendation string `json:"recommendation"`
	TaskID         string `json:"task_id,omitempty"`
	Source         string `json:"source,omitempty"`
	ActionClass    string `json:"action_class,omitempty"`
}

type reviewOOSConcernFixture struct {
	Area           string `json:"area"`
	Description    string `json:"description"`
	WhyNotAFinding string `json:"why_not_a_finding"`
}

type reviewUsageFixture struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	Model            string  `json:"model"`
	CostUSD          float64 `json:"cost_usd"`
}

type reviewAuditMetadataFixture struct {
	RequestID string `json:"request_id"`
	Source    string `json:"source"`
}

func TestResult_DetailsCarriesReviewResultFixture(t *testing.T) {
	originalPayload := reviewResultFixture{
		Source:      "local-review",
		Score:       82.5,
		Disposition: "NEEDS_REVISION",
		Findings: []reviewFindingFixture{
			{
				Severity:       "HIGH",
				Category:       "Completeness",
				File:           "design.md",
				Line:           42,
				Message:        "missing migration path",
				Recommendation: "describe the compatibility path",
				TaskID:         "1000000000000025",
				Source:         "artifact",
				ActionClass:    "AUTO_FIX",
			},
		},
		OutOfScopeConcerns: []reviewOOSConcernFixture{
			{
				Area:           "future cleanup",
				Description:    "legacy callers can be migrated later",
				WhyNotAFinding: "outside this task's implementation phase",
			},
		},
		InScopeSummary: "canonical envelope is present but migration remains",
		Summary:        "review fixture summary",
		Usage: &reviewUsageFixture{
			PromptTokens:     100,
			CompletionTokens: 25,
			TotalTokens:      125,
			Model:            "fixture-model",
			CostUSD:          0.0125,
		},
		Audit: reviewAuditMetadataFixture{
			RequestID: "req-123",
			Source:    "test",
		},
	}

	payloadBytes, err := json.Marshal(originalPayload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	original := result.Result{
		Passed:   false,
		GateName: "design-review",
		Reason:   originalPayload.InScopeSummary,
		Violations: []result.Violation{
			{
				Type:        "Completeness",
				Description: "missing migration path",
				Severity:    "HIGH",
			},
		},
		Details: payloadBytes,
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var roundTripped result.Result
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	assertResultEnvelopeEqual(t, roundTripped, original)

	var extracted reviewResultFixture
	if err := json.Unmarshal(roundTripped.Details, &extracted); err != nil {
		t.Fatalf("unmarshal details: %v", err)
	}
	if !reflect.DeepEqual(extracted, originalPayload) {
		t.Errorf("review fixture mismatch after Details round-trip:\n got:  %#v\n want: %#v", extracted, originalPayload)
	}
}

type gateResultFixture struct {
	Passed     bool                `json:"passed"`
	Violations []result.Violation  `json:"violations"`
	Audit      gateAuditFixture    `json:"audit"`
	Metadata   gateMetadataFixture `json:"metadata"`
}

type gateAuditFixture struct {
	Runner     string `json:"runner"`
	Attempt    int    `json:"attempt"`
	RecordedAt string `json:"recorded_at"`
}

type gateMetadataFixture struct {
	ArtifactDigest string   `json:"artifact_digest"`
	Checks         []string `json:"checks"`
}

func TestResult_DetailsCarriesGateResultFixture(t *testing.T) {
	violations := []result.Violation{
		{
			Type:        "correctness",
			Description: "expected status transition is missing",
			Severity:    "CRITICAL",
		},
		{
			Type:        "coverage",
			Description: "no regression test for failure path",
			Severity:    "MEDIUM",
		},
	}
	originalPayload := gateResultFixture{
		Passed:     false,
		Violations: violations,
		Audit: gateAuditFixture{
			Runner:     "runtime-gate",
			Attempt:    2,
			RecordedAt: "2026-05-20T19:07:47Z",
		},
		Metadata: gateMetadataFixture{
			ArtifactDigest: "sha256:abc123",
			Checks:         []string{"state-machine", "contracts"},
		},
	}

	payloadBytes, err := json.Marshal(originalPayload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	original := result.Result{
		Passed:     originalPayload.Passed,
		GateName:   "transition-contract",
		Reason:     "contract gate failed",
		Violations: violations,
		Details:    payloadBytes,
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var roundTripped result.Result
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}

	assertResultEnvelopeEqual(t, roundTripped, original)

	var extracted gateResultFixture
	if err := json.Unmarshal(roundTripped.Details, &extracted); err != nil {
		t.Fatalf("unmarshal details: %v", err)
	}
	if !reflect.DeepEqual(extracted, originalPayload) {
		t.Errorf("gate fixture mismatch after Details round-trip:\n got:  %#v\n want: %#v", extracted, originalPayload)
	}
}

func TestViolation_RoundTripJSON(t *testing.T) {
	original := result.Violation{
		Type:        "correctness",
		Description: "off-by-one in pagination",
		Severity:    "MEDIUM",
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var roundTripped result.Violation
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !reflect.DeepEqual(roundTripped, original) {
		t.Errorf("round-trip mismatch:\n got:  %#v\n want: %#v", roundTripped, original)
	}
}

func TestResult_FieldSet_Neutrality(t *testing.T) {
	expected := []string{"Details", "DisputeAcknowledgements", "EvaluationSkipped", "Evidence", "GateName", "NoChangeValidated", "NotApplicable", "Passed", "Reason", "ViolationAnnotations", "Violations"}

	got := fieldNames(reflect.TypeOf(result.Result{}))
	sort.Strings(got)

	if !reflect.DeepEqual(got, expected) {
		t.Errorf(
			"core/result.Result field set drifted from neutral contract:\n  got:      %v\n  expected: %v\n\n"+
				"If you need to add domain-shaped data, put it in a producer-owned DTO and serialize it into Result.Details.",
			got, expected,
		)
	}
}

func TestViolation_FieldSet_Neutrality(t *testing.T) {
	expected := []string{"Description", "Remedy", "Severity", "Type"}

	got := fieldNames(reflect.TypeOf(result.Violation{}))
	sort.Strings(got)

	if !reflect.DeepEqual(got, expected) {
		t.Errorf(
			"core/result.Violation field set drifted from neutral contract:\n  got:      %v\n  expected: %v\n\n"+
				"Workflow policy and human-prompt fields belong in producer-owned DTOs, not in the neutral Violation type.",
			got, expected,
		)
	}
}

func assertResultEnvelopeEqual(t *testing.T, got, want result.Result) {
	t.Helper()
	if got.Passed != want.Passed {
		t.Errorf("Passed mismatch: got %v want %v", got.Passed, want.Passed)
	}
	if got.GateName != want.GateName {
		t.Errorf("GateName mismatch: got %q want %q", got.GateName, want.GateName)
	}
	if got.Reason != want.Reason {
		t.Errorf("Reason mismatch: got %q want %q", got.Reason, want.Reason)
	}
	if !reflect.DeepEqual(got.Violations, want.Violations) {
		t.Errorf("Violations mismatch:\n got:  %#v\n want: %#v", got.Violations, want.Violations)
	}
	assertJSONEqual(t, got.Details, want.Details)
}

func assertJSONEqual(t *testing.T, got, want json.RawMessage) {
	t.Helper()
	var gotValue, wantValue any
	if err := json.Unmarshal(got, &gotValue); err != nil {
		t.Fatalf("unmarshal got JSON: %v", err)
	}
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatalf("unmarshal want JSON: %v", err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Errorf("JSON mismatch:\n got:  %#v\n want: %#v", gotValue, wantValue)
	}
}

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

func TestViolationRemedyRoundTrip(t *testing.T) {
	const base = `{"type":"gap","description":"Missing input","severity":"HIGH"`
	for _, authority := range []string{"", "agent", "operator"} {
		wire := base
		if authority != "" {
			wire += `,"remedy":{"command":"sample inspect 7","required_authority":"` + authority + `"}`
		}
		wire += "}"
		var v result.Violation
		if err := json.Unmarshal([]byte(wire), &v); err != nil {
			t.Fatal(err)
		}
		if (v.Remedy != nil) != (authority != "") || v.Remedy != nil && !v.Remedy.Valid() {
			t.Fatalf("unexpected advice: %+v", v)
		}
		raw, err := json.Marshal(v)
		if err != nil || string(raw) != wire {
			t.Fatalf("got %s, %v, want %s", raw, err, wire)
		}
	}
	for _, r := range []result.Remedy{{Command: "x"}, {Command: " ", RequiredAuthority: "agent"}, {Command: "a\nb", RequiredAuthority: "operator"}, {Command: "x", RequiredAuthority: "any"}} {
		if r.Valid() {
			t.Errorf("accepted %+v", r)
		}
	}
}
