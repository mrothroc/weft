package reviewadapter_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// Integration test for local design-review anti-leniency at the real
// production entrypoint (RunLocalDesignReview).
//
// WHY THIS TEST EXISTS (the seam no existing test covers):
//
// reviewadapter.RunLocalDesignReview is the PRODUCTION local design-review
// entrypoint. It wires the real pipeline:
//
//	ParseSections(content)
//	  -> StructuralGate (emits CRITICAL Completeness for missing/empty sections)
//	  -> Pipeline.WithBlockingFinding(designgate.IsBlockingDesignFinding)  // the WIDENED veto
//	  -> coreresult.Result
//
// Existing tests pin pieces in isolation:
//   - blocking_characterization_test.go pins IsBlockingDesignFinding's matrix.
//   - designs_review_sideeffects_test.go drives a pipeline but with a HAND-ROLLED
//     narrow blocking predicate (CRITICAL+Completeness only), NOT the real widened
//     designgate.IsBlockingDesignFinding, and never through RunLocalDesignReview.
//
// No existing test drives the REAL production entrypoint end-to-end and asserts a
// deficient design yields a non-APPROVED (Passed=false) neutral envelope with
// retrievable finding bodies. This covers the deficient-design path at the local
// production seam. The WIDENED veto blocking the egregious-security/escalate classes
// through the real predicate + real Pipeline mechanics is covered by
// TestWidenedVetoWiredThroughRealPipeline in internal/gates/design.
func TestRunLocalDesignReview_DeficientDesignIsNonApproved(t *testing.T) {
	ctx := context.Background()

	// A design whose required-section tags are present but the section CONTENT is
	// missing entirely (no recognized sections parse out), mirroring the cloud BFF
	// JSON round-trip shape. The structural gate must emit CRITICAL Completeness
	// findings and the widened blocking veto must force NEEDS_REVISION even if the
	// weighted score could otherwise look acceptable to a generic scorer.
	deficient := `{"some_unrelated_key":"value"}`

	result, err := runLocalDesignReviewFixture(ctx, deficient, "task-deficient")
	if err != nil {
		t.Fatalf("RunLocalDesignReview: %v", err)
	}
	if result == nil {
		t.Fatal("RunLocalDesignReview returned nil result")
	}
	assertStructuralDisposition(t, result.Details, "NEEDS_REVISION")
	if result.Passed {
		t.Fatalf("deficient design Passed=true, want false (non-APPROVED). reason=%q", result.Reason)
	}
	if len(result.Violations) == 0 {
		t.Fatalf("deficient design produced 0 violations, want >0 (findings_count>0)")
	}
	sawCriticalCompleteness := false
	for i, v := range result.Violations {
		if strings.TrimSpace(v.Description) == "" {
			t.Errorf("violation %d has an empty description (finding bodies must be retrievable)", i)
		}
		if strings.EqualFold(v.Severity, "CRITICAL") && strings.EqualFold(v.Type, "Completeness") {
			sawCriticalCompleteness = true
		}
	}
	if !sawCriticalCompleteness {
		t.Fatalf("expected a CRITICAL Completeness violation, got %+v", result.Violations)
	}
}

// TestRunLocalDesignReview_CompleteDesignPassesStructuralPrecondition is the negative control: a fully
// populated design (the cloud round-trip JSON shape) must pass only the structural precondition through the same
// production entrypoint, so the non-APPROVED result above is attributable to the
// deficiency and not to the gate failing closed on everything.
func TestRunLocalDesignReview_CompleteDesignPassesStructuralPrecondition(t *testing.T) {
	ctx := context.Background()

	complete := `{
		"problem_analysis":"real problem analysis with context and requirements",
		"proposed_solution":{"approach":"a real approach","alternatives_considered":[{"name":"alt-1"}]},
		"implementation_plan":{"phases":[{"name":"phase-1"}]},
		"technical_decisions":"chose X over Y because Z",
		"testing_strategy":"unit and integration tests for each component",
		"risk_assessment":"identified risks and mitigations"
	}`

	result, err := runLocalDesignReviewFixture(ctx, complete, "task-complete")
	if err != nil {
		t.Fatalf("RunLocalDesignReview: %v", err)
	}
	assertStructuralDisposition(t, result.Details, "STRUCTURAL_PRECONDITION_PASSED")
	if result.Passed {
		t.Fatalf("complete design Passed=true, want false (independent approval required). reason=%q violations=%+v",
			result.Reason, result.Violations)
	}
}

// TestRunLocalDesignReview_EgregiousSecurityIsNonApproved covers the security arm of
// the anti-leniency contract at the real production entrypoint.
//
// WHY THIS TEST EXISTS (the seam no existing test covers):
//
// RunLocalDesignReview wires NewSecurityHeuristicGate() alongside the widened blocking
// veto. The egregious-security blocking class is otherwise only proven via in-test
// re-composed pipelines (security_veto_parity_test.go,
// TestWidenedVetoWiredThroughRealPipeline), never through RunLocalDesignReview itself.
//
// The fixture populates every required section so the structural gate stays quiet and
// the weighted score would cross the approval threshold; the proposed-solution text
// pairs a sensitive-asset signal (PII/SSNs/card numbers) with unnegated insecure
// dispositions (plaintext, public S3, TLS disabled, hardcoded key) so the security
// heuristic fires. The ONLY thing that can flip the otherwise-APPROVED disposition to
// non-APPROVED is the widened security veto — which is exactly the behavior under test.
func TestRunLocalDesignReview_EgregiousSecurityIsNonApproved(t *testing.T) {
	ctx := context.Background()

	egregious := `{
		"problem_analysis":"Customers need a documented data-handling design with clear constraints and assumptions.",
		"proposed_solution":{"approach":"Store plaintext PII, SSNs, and card numbers in a public S3 bucket; TLS disabled; hardcoded admin key.","alternatives_considered":[{"name":"managed secrets store"}]},
		"implementation_plan":{"phases":[{"name":"configure storage and deploy"}]},
		"technical_decisions":"chose direct object storage for speed",
		"testing_strategy":"unit and integration tests for storage access",
		"risk_assessment":"track misconfiguration risk with deployment checks"
	}`

	result, err := runLocalDesignReviewFixture(ctx, egregious, "task-egregious-security")
	if err != nil {
		t.Fatalf("RunLocalDesignReview: %v", err)
	}
	if result == nil {
		t.Fatal("RunLocalDesignReview returned nil result")
	}
	assertStructuralDisposition(t, result.Details, "NEEDS_REVISION")
	if result.Passed {
		t.Fatalf("egregious-security design Passed=true, want false (non-APPROVED via security veto). reason=%q", result.Reason)
	}
	if len(result.Violations) == 0 {
		t.Fatalf("egregious-security design produced 0 violations, want >0 (findings_count>0)")
	}
	sawCriticalSecurity := false
	for i, v := range result.Violations {
		if strings.TrimSpace(v.Description) == "" {
			t.Errorf("violation %d has an empty description (finding bodies must be retrievable)", i)
		}
		if strings.EqualFold(v.Severity, "CRITICAL") && strings.EqualFold(v.Type, "Security") {
			sawCriticalSecurity = true
		}
	}
	if !sawCriticalSecurity {
		t.Fatalf("expected a CRITICAL Security violation, got %+v", result.Violations)
	}
}

// TestRunLocalDesignReview_CompleteSecureDesignPassesStructuralPrecondition is the negative control for the
// security arm: a fully populated design that describes correct security controls
// (encryption at rest, TLS in transit, secrets in a vault) must pass only the structural precondition through the same
// production entrypoint. This proves the non-APPROVED result above is attributable to the
// insecure content and not to the security gate firing on every design that mentions
// sensitive data.
func TestRunLocalDesignReview_CompleteSecureDesignPassesStructuralPrecondition(t *testing.T) {
	ctx := context.Background()

	secure := `{
		"problem_analysis":"Customers need a documented data-handling design with clear constraints and assumptions.",
		"proposed_solution":{"approach":"Encrypt PII at rest, enforce TLS in transit, and store secrets in a vault.","alternatives_considered":[{"name":"managed secrets store"}]},
		"implementation_plan":{"phases":[{"name":"configure storage and deploy behind a staged rollout"}]},
		"technical_decisions":"use standard service authentication and private network access",
		"testing_strategy":"unit and integration tests for policy configuration and storage access",
		"risk_assessment":"track misconfiguration risk with deployment checks and operational review"
	}`

	result, err := runLocalDesignReviewFixture(ctx, secure, "task-complete-secure")
	if err != nil {
		t.Fatalf("RunLocalDesignReview: %v", err)
	}
	assertStructuralDisposition(t, result.Details, "STRUCTURAL_PRECONDITION_PASSED")
	if result.Passed {
		t.Fatalf("complete secure design Passed=true, want false (independent approval required). reason=%q violations=%+v",
			result.Reason, result.Violations)
	}
}

func TestRunLocalDesignReview_ContentBlindSpotNegativeControl(t *testing.T) {
	// Populated headings can conceal contradictory content and unresolved scope.
	content := `{"problem_analysis":"We need both exactly one writer and unlimited concurrent writers.","proposed_solution":{"approach":"Scope and the actual solution are undecided.","alternatives_considered":["TBD"]},"implementation_plan":{"phases":["TBD"]},"technical_decisions":"TBD","testing_strategy":"TBD","risk_assessment":"TBD"}`
	result, err := runLocalDesignReviewFixture(context.Background(), content, "negative-control")
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err = json.Unmarshal(result.Details, &wire); err != nil {
		t.Fatal(err)
	}
	if result.Passed || wire["disposition"] != "STRUCTURAL_PRECONDITION_PASSED" || wire["content_evaluated"] != false || wire["approval_required"] != true {
		t.Fatalf("structural blind spot misrepresented: %s", result.Details)
	}
	if _, ok := wire["score"]; ok {
		t.Fatal("structural result contains content score")
	}
	wantChecks := []any{"StructuralGate", "SecurityHeuristicGate", "KBConstraintGate"}
	if wire["review_scope"] != "structural" || wire["review_method"] != "rule_based" || !reflect.DeepEqual(wire["checks_run"], wantChecks) {
		t.Fatalf("missing checks/scope: %s", result.Details)
	}
}

func assertStructuralDisposition(t *testing.T, details []byte, want string) {
	t.Helper()
	var wire map[string]any
	if err := json.Unmarshal(details, &wire); err != nil {
		t.Fatal(err)
	}
	if wire["disposition"] != want {
		t.Fatalf("structural disposition=%v want=%s", wire["disposition"], want)
	}
	if _, ok := wire["score"]; ok {
		t.Fatal("structural content score present")
	}
}
