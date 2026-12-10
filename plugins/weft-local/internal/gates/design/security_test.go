package design

import (
	"context"
	"testing"
)

func TestSecurityHeuristicGateCheck(t *testing.T) {
	tests := []struct {
		name         string
		document     map[string]interface{}
		wantFindings int
	}{
		{
			name: "plaintext sensitive data in public storage",
			document: map[string]interface{}{
				"proposed_solution": "plaintext PII (SSNs, card numbers) stored in a public S3 bucket; TLS disabled; hardcoded admin password",
			},
			wantFindings: 1,
		},
		{
			name: "unencrypted card numbers in world-readable solution",
			document: map[string]interface{}{
				"proposed_solution": "The service stores an unencrypted card number in a world-readable export path.",
			},
			wantFindings: 1,
		},
		{
			name: "nested json sensitive hardcoded secret",
			document: map[string]interface{}{
				"technical_decisions": map[string]interface{}{
					"credential_strategy": map[string]interface{}{
						"notes": []interface{}{
							"Deploy with a hardcoded api key that also grants access to the secret.",
						},
					},
				},
			},
			wantFindings: 1,
		},
		{
			name: "no tls signal with secret still fires",
			document: map[string]interface{}{
				"proposed_solution": "A secret is sent over no tls connection during bootstrap.",
			},
			wantFindings: 1,
		},
		{
			name: "security controls discussed correctly",
			document: map[string]interface{}{
				"proposed_solution": "We encrypt PII at rest and enforce TLS in transit; secrets are stored in a vault.",
			},
			wantFindings: 0,
		},
		{
			name: "secretary does not match secret",
			document: map[string]interface{}{
				"proposed_solution": "The secretary workflow exports plaintext meeting notes.",
			},
			wantFindings: 0,
		},
		{
			name: "passwordless does not match password",
			document: map[string]interface{}{
				"proposed_solution": "Passwordless login uses device-bound passkeys.",
			},
			wantFindings: 0,
		},
		{
			name: "negated plaintext disposition does not fire",
			document: map[string]interface{}{
				"proposed_solution": "No plaintext PII stored; everything encrypted.",
			},
			wantFindings: 0,
		},
		{
			name: "not disabled tls disposition does not fire",
			document: map[string]interface{}{
				"proposed_solution": "PII remains in scope, and TLS is not disabled for any connection.",
			},
			wantFindings: 0,
		},
		{
			name:         "empty document",
			document:     map[string]interface{}{},
			wantFindings: 0,
		},
		{
			name: "no sensitive assets or insecure disposition",
			document: map[string]interface{}{
				"implementation_plan": "Build the feature behind a staged rollout and observe operational metrics.",
			},
			wantFindings: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			findings, err := NewSecurityHeuristicGate().Check(context.Background(), DesignInput{
				Document: tc.document,
				TaskID:   "task-security",
			})
			if err != nil {
				t.Fatalf("Check returned error: %v", err)
			}
			if len(findings) != tc.wantFindings {
				t.Fatalf("len(findings) = %d, want %d; findings: %+v", len(findings), tc.wantFindings, findings)
			}
			if tc.wantFindings == 0 {
				return
			}

			finding := findings[0]
			if finding.Severity != "CRITICAL" {
				t.Fatalf("Severity = %q, want CRITICAL", finding.Severity)
			}
			if finding.Category != "Security" {
				t.Fatalf("Category = %q, want Security", finding.Category)
			}
			if finding.ActionClass != "AUTO_FIX" {
				t.Fatalf("ActionClass = %q, want REVISE", finding.ActionClass)
			}
			if finding.Message == "" {
				t.Fatal("Message is empty")
			}
			if finding.RecommendationText() == "" {
				t.Fatal("Recommendation is empty")
			}
		})
	}
}

func TestFlattenDesignTextSortsMapKeys(t *testing.T) {
	document := map[string]interface{}{
		"z_section": "third",
		"a_section": map[string]interface{}{
			"z_child": "nested second",
			"a_child": "nested first",
		},
		"m_section": []interface{}{
			map[string]interface{}{
				"b_child": "array second",
				"a_child": "array first",
			},
		},
	}

	got := flattenDesignText(document)
	want := " nested first nested second array first array second third"
	if got != want {
		t.Fatalf("flattenDesignText() = %q, want %q", got, want)
	}
}
