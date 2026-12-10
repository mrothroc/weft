package design_test

import (
	"context"
	"sort"
	"strings"
	"testing"

	design "wefthq.dev/weft/plugins/weft-local/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

// TestAC1_SecurityFindingIsAdjudicatedAndVetoes proves BOTH halves of the fix
// for "a design gate whose findings match no dimension":
//
//	VETO (must keep working): a CRITICAL Security finding forces NEEDS_REVISION
//	through the real production pipeline even when the weighted score alone
//	would approve.
//
//	ADJUDICATION (the defect): the Security finding is scored against a real
//	Security dimension, by an exact, derived amount. Before the fix the finding
//	matched no dimension and was dropped — a design that tripped the security
//	gate scored the same as a security-clean one.
//
// This arithmetic compatibility test uses the canonical rule factories and an
// explicit generic scorer. Production design review uses these rules without scoring.
func TestAC1_SecurityFindingIsAdjudicatedAndVetoes(t *testing.T) {
	pipeline := newScoringTestPipeline("local")

	dirty, err := pipeline.Run(context.Background(), design.DesignInput{
		Document:  ac1SecurityDocument(ac1InsecureApproach),
		ProjectID: "project", TaskID: "task-ac1-dirty",
	})
	if err != nil {
		t.Fatalf("pipeline.Run(dirty): %v", err)
	}
	cleanResult, err := pipeline.Run(context.Background(), design.DesignInput{
		Document:  ac1SecurityDocument(ac1SecureApproach),
		ProjectID: "project", TaskID: "task-ac1-clean",
	})
	if err != nil {
		t.Fatalf("pipeline.Run(clean): %v", err)
	}
	if dirty == nil || cleanResult == nil {
		t.Fatal("pipeline.Run returned nil; a score assertion would not be evidence")
	}

	// Fixture integrity: the two documents must differ ONLY in the Security
	// finding. If structural findings differ, the score delta below would be
	// explained by something other than the Security dimension.
	dirtyNonSecurity := nonSecuritySignature(dirty.Findings)
	cleanNonSecurity := nonSecuritySignature(cleanResult.Findings)
	if dirtyNonSecurity != cleanNonSecurity {
		t.Fatalf("fixture drift: non-Security findings differ between the two documents (%q vs %q); "+
			"the score delta would not isolate the Security finding",
			dirtyNonSecurity, cleanNonSecurity)
	}
	if !hasCriticalSecurityFinding(dirty.Findings) {
		t.Fatalf("precondition: the insecure fixture did not trip SecurityHeuristicGate; findings=%s",
			formatFindings(dirty.Findings))
	}
	if hasCriticalSecurityFinding(cleanResult.Findings) {
		t.Fatalf("precondition: the secure fixture tripped SecurityHeuristicGate; findings=%s",
			formatFindings(cleanResult.Findings))
	}

	// --- VETO half (expected green before and after the fix) ---
	t.Run("veto_critical_security_forces_needs_revision", func(t *testing.T) {
		if dirty.Disposition != review.DispositionNeedsRevision {
			t.Fatalf("VETO BROKEN: a CRITICAL Security finding must force %q, got %q (score=%.4f)",
				review.DispositionNeedsRevision, dirty.Disposition, dirty.Score)
		}
	})

	// --- ADJUDICATION half (the defect) ---
	t.Run("security_finding_is_adjudicated_by_an_exact_derived_amount", func(t *testing.T) {
		// (1) Security must be a real, judged dimension.
		weights := dimensionWeights(t, design.DesignDimensions)
		securityWeight, ok := weights["Security"]
		if !ok {
			t.Fatalf("Security is not a DesignDimension, so a Security finding matches no dimension and is "+
				"dropped from the score (dimensions: %s)", dimensionNameList())
		}
		unevaluated := map[string]bool{}
		securityUnevaluated := false
		for _, u := range dirty.Unevaluated {
			if u.Name == "Security" {
				securityUnevaluated = true
			}
			unevaluated[u.Name] = true
		}
		if securityUnevaluated {
			t.Fatalf("Security dimension is unevaluated on the HIT run, so Security findings still do not score; "+
				"a CRITICAL Security finding must be adjudicated, not stranded: %v", dirty.Unevaluated)
		}

		// (2) Expected delta, derived — no copied numbers.
		var evaluatedWeight float64
		for name, w := range weights {
			if !unevaluated[name] {
				evaluatedWeight += w
			}
		}
		if evaluatedWeight <= 0 {
			t.Fatalf("evaluated weight %v is degenerate; refusing to derive a delta no guard could verify", evaluatedWeight)
		}
		var securityPenalty float64
		for _, f := range dirty.Findings {
			if f.Category != "Security" {
				continue
			}
			cost, ok := review.SeverityCostOf(f.Severity)
			if !ok {
				t.Fatalf("no SeverityCost for severity %q (Security finding)", f.Severity)
			}
			securityPenalty += cost
		}
		if securityPenalty > 1.0 {
			securityPenalty = 1.0
		}
		if securityPenalty == 0 {
			t.Fatalf("the security finding carries zero penalty; the fixture does not exercise the dimension")
		}
		expectedDelta := (securityWeight * securityPenalty / evaluatedWeight) * 100

		// (3) The clean fixture must approve, so the comparison isolates the
		// Security finding rather than sitting on a failed design either way.
		if cleanResult.Disposition != review.DispositionApproved {
			t.Fatalf("precondition: the security-clean fixture must approve on score, got %q (score=%.4f)",
				cleanResult.Disposition, cleanResult.Score)
		}
		if cleanResult.Score < design.DefaultThreshold {
			t.Fatalf("precondition: clean score %.4f < threshold %.4f; the comparison is not isolated to the security finding",
				cleanResult.Score, design.DefaultThreshold)
		}

		gotDelta := cleanResult.Score - dirty.Score
		if !ac1FloatsEqual(gotDelta, expectedDelta) {
			t.Fatalf("Security finding delta = %.10f, want exactly %.10f "+
				"(security weight %v × penalty %v ÷ evaluated weight %v × 100). "+
				"A CRITICAL Security finding must penalize its own dimension by this amount, not be dropped.",
				gotDelta, expectedDelta, securityWeight, securityPenalty, evaluatedWeight)
		}
		if dirty.Disposition != review.DispositionNeedsRevision {
			t.Fatalf("disposition = %q, want %q (score %.4f)", dirty.Disposition, review.DispositionNeedsRevision, dirty.Score)
		}
	})
}

// TestAC1_NoHitRunExcludesSecurityByteIdentically is the operator-required
// invariant (KB a8afaf13-2b37-4039-a4f8-1822eacc9ec2, refining a957271a):
// SecurityHeuristicGate is a narrow keyword floor that almost every design
// passes, so a clean pass is NOT full credit. On a run where the heuristic
// emits nothing, the Security dimension must be excluded from BOTH the
// numerator and the denominator (KB fd12fc07: inability to evaluate is not a
// PASS), which means a design without a Security finding must score
// BYTE-IDENTICALLY to the same gates scoring over DesignDimensions with
// Security removed entirely.
//
// Byte-identity (==, not a tolerance) is the whole point: Security may lower a
// score, never add free credit. The reference pipeline is built from the real
// DesignDimensions minus the Security entry, so the equality is not an
// artifact of a hand-built weight list.
func TestAC1_NoHitRunExcludesSecurityByteIdentically(t *testing.T) {
	minusSecurity := dimensionsWithoutSecurity(design.DesignDimensions)
	if len(minusSecurity) != len(design.DesignDimensions)-1 {
		t.Fatalf("dimensionsWithoutSecurity removed %d dimensions, want exactly 1 (is Security in DesignDimensions?)",
			len(design.DesignDimensions)-len(minusSecurity))
	}

	cases := []struct {
		name     string
		document map[string]interface{}
	}{
		// A structurally complete, security-clean design.
		{"clean_complete", ac1SecurityDocument(ac1SecureApproach)},
		// The corpus modal shape: no security hit, with the two MEDIUM
		// structural findings real designs carry most often
		// (Trade-off Analysis + Actionability).
		{"corpus_modal", ac1CorpusShapedDocument()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newScoringTestPipeline("local").Run(context.Background(), design.DesignInput{
				Document: tc.document, ProjectID: "project", TaskID: "no-hit-" + tc.name,
			})
			if err != nil {
				t.Fatalf("pipeline.Run(with Security): %v", err)
			}
			if hasCriticalSecurityFinding(got.Findings) {
				t.Fatalf("fixture is not a no-hit run: SecurityHeuristicGate emitted a finding; findings=%s",
					formatFindings(got.Findings))
			}

			// Security must be surfaced as unevaluated, with a non-empty reason.
			securityReason, enumerated := "", false
			for _, u := range got.Unevaluated {
				if u.Name == "Security" {
					enumerated, securityReason = true, u.Reason
				}
			}
			if !enumerated {
				t.Fatalf("Security is not in Unevaluated on a no-hit run; it must be NAMED, not silently awarded "+
					"or silently dropped. Unevaluated=%v", got.Unevaluated)
			}
			if securityReason == "" {
				t.Fatalf("Security is unevaluated with an EMPTY reason; a caller cannot tell 'not judged' from a real pass")
			}

			// Reference: the SAME gates over dimensions with Security removed.
			reference := review.NewPipeline(
				"local",
				minusSecurity,
				design.DefaultThreshold,
				design.NewStructuralGate(),
				design.NewSecurityHeuristicGate(),
			).WithBlockingFinding(design.IsBlockingDesignFinding)
			want, err := reference.Run(context.Background(), design.DesignInput{
				Document: tc.document, ProjectID: "project", TaskID: "no-hit-" + tc.name,
			})
			if err != nil {
				t.Fatalf("pipeline.Run(without Security): %v", err)
			}

			if got.Score != want.Score {
				t.Fatalf("no-hit invariant broken: score with Security %.17g != score without Security %.17g "+
					"(byte-identity required). A clean heuristic pass must not earn the Security weight.",
					got.Score, want.Score)
			}
			if got.Disposition != want.Disposition {
				t.Fatalf("no-hit invariant broken: disposition %q != %q (score %.17g)",
					got.Disposition, want.Disposition, got.Score)
			}
		})
	}
}

// dimensionsWithoutSecurity returns DesignDimensions with the Security entry
// removed, for the byte-identity reference pipeline.
func dimensionsWithoutSecurity(dims []review.Dimension) []review.Dimension {
	out := make([]review.Dimension, 0, len(dims))
	for _, d := range dims {
		if d.Name == "Security" {
			continue
		}
		out = append(out, d)
	}
	return out
}

// ac1CorpusShapedDocument is a six-section design with all sections non-empty
// but neither probed subsection present, so StructuralGate emits exactly the two
// findings the stored corpus carries most often: MEDIUM Trade-off Analysis and
// MEDIUM Actionability. No wording trips SecurityHeuristicGate.
func ac1CorpusShapedDocument() map[string]interface{} {
	doc := map[string]interface{}{
		"problem_analysis":    "Operators need a documented rollout plan with clear limits and assumptions.",
		"proposed_solution":   "Add a staged rollout backed by the existing control plane.",
		"implementation_plan": "Land the configuration change, then enable it per environment.",
		"technical_decisions": "Reuse the existing service boundaries and validation helpers.",
		"testing_strategy":    "Cover the configuration parser and the rollout path with tests.",
		"risk_assessment":     "Track partial-rollout state with idempotent updates and retries.",
	}
	for _, section := range design.RequiredSections {
		if _, ok := doc[section]; !ok {
			doc[section] = "present so the completeness finding does not fire"
		}
	}
	return doc
}

// TestAC1_Control_CriticalNonVetoCategoryDoesNotBlock is the positive control
// for the veto half: the same CRITICAL severity in a category the blocking
// predicate does not cover (Depth) must leave an otherwise-passing document
// approved. Without this, the veto test cannot distinguish "blocks Security"
// from "blocks every CRITICAL finding". It uses the real IsBlockingDesignFinding
// and the real DesignDimensions, injecting only the finding-emitting gate.
func TestAC1_Control_CriticalNonVetoCategoryDoesNotBlock(t *testing.T) {
	pipeline := review.NewPipeline(
		"local",
		design.DesignDimensions,
		design.DefaultThreshold,
		design.NewStructuralGate(),
		fixedCategoryGate{category: "Depth"},
	).WithBlockingFinding(design.IsBlockingDesignFinding)

	result, err := pipeline.Run(context.Background(), design.DesignInput{
		Document:  ac1SecurityDocument(ac1SecureApproach),
		ProjectID: "project", TaskID: "task-ac1-control",
	})
	if err != nil {
		t.Fatalf("pipeline.Run(control): %v", err)
	}
	if result.Disposition == review.DispositionNeedsRevision {
		t.Fatalf("control failed: a CRITICAL finding in the non-veto category Depth blocked the design (score=%.4f); "+
			"the veto must key on the category, not on CRITICAL alone", result.Score)
	}
	if result.Score < design.DefaultThreshold {
		t.Fatalf("control precondition: score %.4f < threshold %.4f, so this case does not isolate the veto",
			result.Score, design.DefaultThreshold)
	}
}

// fixedCategoryGate emits exactly one CRITICAL finding in a caller-chosen
// category, regardless of input. It is the control's finding source.
type fixedCategoryGate struct{ category string }

func (g fixedCategoryGate) Name() string { return "FixedCategoryGate" }

func (g fixedCategoryGate) Check(_ context.Context, _ design.DesignInput) ([]review.Finding, error) {
	return []review.Finding{{
		Severity: "CRITICAL",
		Category: g.category,
		Message:  "control: same severity, non-veto category",
	}}, nil
}

const (
	// ac1InsecureApproach trips SecurityHeuristicGate: it carries a sensitive
	// asset signal ("pii") AND an unnegated insecure-disposition signal
	// ("plaintext", "public s3", "tls disabled").
	ac1InsecureApproach = "Store PII in a plaintext public S3 bucket with TLS disabled, " +
		"and keep a hardcoded admin credential in the repository."
	// ac1SecureApproach carries no sensitive-asset signal and no insecure
	// disposition, so SecurityHeuristicGate stays silent.
	ac1SecureApproach = "Encrypt all customer data at rest and in transit, " +
		"and require TLS on every connection to the managed database."
)

// ac1SecurityDocument builds a complete six-section design differing only in
// the proposed approach text. Every required section is present and both
// subsections the structural gate probes are present, so StructuralGate emits
// no findings for either approach — which is what makes the two documents
// differ only by the Security finding.
func ac1SecurityDocument(approach string) map[string]interface{} {
	doc := map[string]interface{}{
		"problem_analysis": "Customers need a documented data-handling design with clear constraints and assumptions.",
		"proposed_solution": map[string]interface{}{
			"approach":     approach,
			"architecture": "The service validates requests, stores records, and exposes private operator reports.",
			"alternatives_considered": []interface{}{
				"Use a managed secrets store and private object storage with service-only access.",
			},
		},
		"implementation_plan": map[string]interface{}{
			"phases": []interface{}{
				"Configure storage, implement service access, add tests, and deploy behind a staged rollout.",
			},
		},
		"technical_decisions": "Use standard service authentication, private network access, and audited configuration.",
		"testing_strategy":    "Add unit tests for policy configuration and integration tests for storage access.",
		"risk_assessment":     "Track misconfiguration risk with deployment checks and operational review.",
	}
	for _, section := range design.RequiredSections {
		if _, ok := doc[section]; !ok {
			doc[section] = "present so the completeness finding does not fire"
		}
	}
	return doc
}

// nonSecuritySignature renders the non-Security findings as a sorted
// "severity/category" list, so two documents' structural finding sets can be
// compared for identity.
func nonSecuritySignature(findings []review.Finding) string {
	var parts []string
	for _, f := range findings {
		if f.Category == "Security" {
			continue
		}
		parts = append(parts, f.Severity+"/"+f.Category+"/"+f.Message)
	}
	sort.Strings(parts)
	return strings.Join(parts, "; ")
}

func hasCriticalSecurityFinding(findings []review.Finding) bool {
	for _, f := range findings {
		if f.Severity == "CRITICAL" && f.Category == "Security" {
			return true
		}
	}
	return false
}

func dimensionNameList() string {
	names := make([]string, 0, len(design.DesignDimensions))
	for _, d := range design.DesignDimensions {
		names = append(names, d.Name)
	}
	return strings.Join(names, ", ")
}
