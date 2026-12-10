package review

import "testing"

// GateViolations keeps every finding in order and always ends with the
// attestation requirement, so a failed design gate explains itself whether or
// not the structural review found anything.
func TestStructuralDesignReviewGateViolations(t *testing.T) {
	for name, findings := range map[string][]Finding{
		"clean":         {},
		"with findings": {{Severity: "CRITICAL", Category: "completeness", Message: "missing testing_strategy"}, {Severity: "LOW", Category: "clarity", Message: "vague phases"}},
	} {
		t.Run(name, func(t *testing.T) {
			vs := StructuralDesignReviewResult{Findings: findings}.GateViolations()
			if len(vs) != len(findings)+1 {
				t.Fatalf("got %d violations for %d findings: %+v", len(vs), len(findings), vs)
			}
			for i, f := range findings {
				if vs[i].Type != f.Category || vs[i].Description != f.Message || vs[i].Severity != f.Severity {
					t.Fatalf("violation %d = %+v, want finding %+v in order", i, vs[i], f)
				}
			}
			last := vs[len(vs)-1]
			if last.Type != "attestation_required" || last.Severity != "HIGH" || last.Description == "" {
				t.Fatalf("last violation does not state the attestation requirement: %+v", last)
			}
		})
	}
}
