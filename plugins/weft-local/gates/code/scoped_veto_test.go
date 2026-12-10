package code

import "testing"

// TestWouldVetoScoped is the plugin-policy predicate behind both the
// release-scoped ScopedDisposition veto and the unscoped envelope's
// scoped_would_veto field. The two callers must agree: a weighted score
// cannot approve past a HIGH/CRITICAL finding.
func TestWouldVetoScoped(t *testing.T) {
	cases := []struct {
		name     string
		findings []Finding
		want     bool
	}{
		{"no findings", nil, false},
		{"info only", []Finding{{Severity: "INFO", Category: "Best Practices"}}, false},
		{"medium only", []Finding{{Severity: "MEDIUM", Category: "Code Quality"}}, false},
		{"warning is not vetoing", []Finding{{Severity: "WARNING", Category: "Code Quality"}}, false},
		{"low is not vetoing", []Finding{{Severity: "LOW", Category: "Code Quality"}}, false},
		{"high vetoes", []Finding{{Severity: "HIGH", Category: "Best Practices"}}, true},
		{"critical vetoes", []Finding{{Severity: "CRITICAL", Category: "Security"}}, true},
		{"lowercase severity is normalized", []Finding{{Severity: "critical", Category: "Security"}}, true},
		{"padded severity is normalized", []Finding{{Severity: "  High  ", Category: "Best Practices"}}, true},
		{"one veto among many", []Finding{{Severity: "INFO"}, {Severity: "MEDIUM"}, {Severity: "CRITICAL"}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := WouldVetoScoped(tc.findings); got != tc.want {
				t.Fatalf("WouldVetoScoped(%+v) = %v, want %v", tc.findings, got, tc.want)
			}
		})
	}
}

// TestScopedDispositionUsesWouldVetoScoped pins that the exported predicate and
// ScopedDisposition cannot drift: every HIGH/CRITICAL input that WouldVetoScoped
// flags must also refuse scoped approval regardless of the weighted score.
func TestScopedDispositionUsesWouldVetoScoped(t *testing.T) {
	for _, severity := range []string{"HIGH", "CRITICAL"} {
		findings := []Finding{{Severity: severity, Category: "Security"}}
		if !WouldVetoScoped(findings) {
			t.Fatalf("WouldVetoScoped must flag %s", severity)
		}
		if got := ScopedDisposition(findings, 99); got != DispositionNeedsRevision {
			t.Fatalf("ScopedDisposition(%s, 99) = %q, want %q", severity, got, DispositionNeedsRevision)
		}
	}
	if WouldVetoScoped([]Finding{{Severity: "MEDIUM"}}) {
		t.Fatal("MEDIUM must not veto")
	}
}
