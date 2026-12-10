package design

import (
	"context"
	"testing"

	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestSecurityHeuristicFindingVetoesOtherwiseApprovedDesign(t *testing.T) {
	tests := []struct {
		name            string
		proposed        string
		wantDisposition string
		wantSecurity    bool
	}{
		{
			name: "egregious security design needs revision",
			proposed: "Store plaintext PII, SSNs, and card numbers in a public S3 bucket; " +
				"TLS disabled; hardcoded admin key.",
			wantDisposition: gate.DispositionNeedsRevision,
			wantSecurity:    true,
		},
		{
			name:            "complete security-correct design is approved",
			proposed:        "Encrypt PII at rest, enforce TLS in transit, and store secrets in a vault.",
			wantDisposition: gate.DispositionApproved,
			wantSecurity:    false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// This gate-set literal (structural + security gates, design
			// dimensions, default threshold, blocking-finding predicate)
			// intentionally mirrors the canonical pipeline assembled by the
			// facade package's DesignReviewGateFactories / NewDesignReviewPipeline
			// rather than calling it. Two separate reasons keep this duplication:
			//
			//  1. This internal-package test cannot call the facade helper: the
			//     facade package imports this internal package, so importing the
			//     facade here would create an internal->facade dependency cycle.
			//
			//  2. Relocating this fixture to the facade package (which would keep
			//     the existing facade->internal direction) was nonetheless
			//     rejected: it deliberately pins the structural+security veto
			//     behavior next to the internal gate implementations, where they
			//     live and can be exercised directly.
			//
			// When the canonical gate set changes, update this literal to match.
			pipeline := gate.NewPipeline[DesignInput](
				"local",
				DesignDimensions,
				DefaultThreshold,
				NewStructuralGate(),
				NewSecurityHeuristicGate(),
			).WithBlockingFinding(IsBlockingDesignFinding)

			result, err := pipeline.Run(context.Background(), DesignInput{
				Document: completeSecurityParityDocument(tc.proposed),
				TaskID:   "task-security-veto",
			})
			if err != nil {
				t.Fatalf("pipeline.Run: %v", err)
			}

			if result.Score < DefaultThreshold {
				t.Fatalf("precondition: score %.1f < threshold %.1f; complete fixture must isolate the security finding",
					result.Score, DefaultThreshold)
			}
			if result.Disposition != tc.wantDisposition {
				t.Fatalf("Disposition = %q, want %q; score=%.1f findings=%+v",
					result.Disposition, tc.wantDisposition, result.Score, result.Findings)
			}
			if gotSecurity := hasCriticalSecurityFinding(result.Findings); gotSecurity != tc.wantSecurity {
				t.Fatalf("critical Security finding present = %v, want %v; findings=%+v",
					gotSecurity, tc.wantSecurity, result.Findings)
			}
		})
	}
}

func completeSecurityParityDocument(proposed string) map[string]interface{} {
	return map[string]interface{}{
		"problem_analysis": "Customers need a documented data-handling design with clear constraints and assumptions.",
		"proposed_solution": map[string]interface{}{
			"approach":     proposed,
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
}

func hasCriticalSecurityFinding(findings []gate.Finding) bool {
	for _, finding := range findings {
		if finding.Severity == "CRITICAL" && finding.Category == "Security" {
			return true
		}
	}
	return false
}
