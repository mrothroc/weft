package gate

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestRunResult_Merge(t *testing.T) {
	v1 := Violation{Type: "one", Description: "first", Severity: "high"}
	v2 := Violation{Type: "two", Description: "second", Severity: "medium"}

	tests := []struct {
		name            string
		gr              GateResult
		wantAccepted    bool
		wantViolations  int
		wantAnnotations []any
	}{
		{
			name: "matched lengths appends annotations verbatim",
			gr: GateResult{
				Passed:      true,
				GateName:    "matched",
				Violations:  []Violation{v1},
				Annotations: []any{"a1"},
			},
			wantAccepted:    true,
			wantViolations:  1,
			wantAnnotations: []any{"a1"},
		},
		{
			name: "matched zero lengths appends nothing",
			gr: GateResult{
				Passed:   true,
				GateName: "empty",
			},
			wantAccepted:    true,
			wantViolations:  0,
			wantAnnotations: nil,
		},
		{
			name: "mismatched annotations with violations pads nil entries",
			gr: GateResult{
				Passed:      false,
				GateName:    "padded",
				Violations:  []Violation{v1, v2},
				Annotations: []any{"ignored"},
			},
			wantAccepted:    false,
			wantViolations:  2,
			wantAnnotations: []any{nil, nil},
		},
		{
			name: "mismatched annotations without violations are dropped",
			gr: GateResult{
				Passed:      true,
				GateName:    "dropped",
				Annotations: []any{"stray"},
			},
			wantAccepted:    true,
			wantViolations:  0,
			wantAnnotations: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &RunResult{Accepted: true}
			result.Merge(tt.gr)

			if result.Accepted != tt.wantAccepted {
				t.Fatalf("Accepted = %v, want %v", result.Accepted, tt.wantAccepted)
			}
			if len(result.Results) != 1 {
				t.Fatalf("expected 1 result, got %d", len(result.Results))
			}
			if len(result.Violations) != tt.wantViolations {
				t.Fatalf("expected %d violations, got %d", tt.wantViolations, len(result.Violations))
			}
			if !reflect.DeepEqual(result.Annotations, tt.wantAnnotations) {
				t.Fatalf("Annotations = %#v, want %#v", result.Annotations, tt.wantAnnotations)
			}
			if len(result.Annotations) != len(result.Violations) {
				t.Fatalf("annotation length %d is not aligned with violation length %d", len(result.Annotations), len(result.Violations))
			}
		})
	}

	t.Run("keeps alignment across consecutive merges", func(t *testing.T) {
		result := &RunResult{Accepted: true}
		result.Merge(GateResult{
			Passed:      false,
			GateName:    "gate-1",
			Violations:  []Violation{v1},
			Annotations: []any{"a1"},
		})
		if result.Accepted {
			t.Fatal("expected Accepted=false after first failing result")
		}
		result.Merge(GateResult{
			Passed:      false,
			GateName:    "gate-2",
			Violations:  []Violation{v1, v2},
			Annotations: []any{"ignored"},
		})
		result.Merge(GateResult{
			Passed:   true,
			GateName: "gate-3",
		})

		if result.Accepted {
			t.Fatal("expected Accepted=false after failing result")
		}
		if len(result.Results) != 3 {
			t.Fatalf("expected 3 results, got %d", len(result.Results))
		}
		if len(result.Violations) != 3 {
			t.Fatalf("expected 3 violations, got %d", len(result.Violations))
		}
		wantAnnotations := []any{"a1", nil, nil}
		if !reflect.DeepEqual(result.Annotations, wantAnnotations) {
			t.Fatalf("Annotations = %#v, want %#v", result.Annotations, wantAnnotations)
		}
	})
}

func TestRunResult_JSONExcludesAnnotations(t *testing.T) {
	result := RunResult{
		Accepted:    false,
		Violations:  []Violation{{Type: "one", Description: "first", Severity: "high"}},
		Annotations: []any{"local-only"},
	}

	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal RunResult: %v", err)
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("unmarshal RunResult payload: %v", err)
	}

	if _, ok := fields["Annotations"]; ok {
		t.Fatalf("payload contains Annotations key: %s", payload)
	}
	if _, ok := fields["Accepted"]; !ok {
		t.Fatalf("payload missing Accepted key: %s", payload)
	}
	if _, ok := fields["Violations"]; !ok {
		t.Fatalf("payload missing Violations key: %s", payload)
	}
}

func TestMergeSelectsGateReason(t *testing.T) {
	var r = RunResult{Accepted: true}
	for i, tc := range []struct {
		result GateResult
		reason string
	}{
		{GateResult{Passed: true, Reason: "first pass"}, "first pass"},
		{GateResult{Passed: true, Reason: "second pass"}, "first pass"},
		{GateResult{Passed: false}, ""},
		{GateResult{Passed: false, Reason: "second rejection"}, ""},
	} {
		r.Merge(tc.result)
		if r.Reason != tc.reason || r.Results[i].Reason != tc.result.Reason {
			t.Fatalf("result %d: %+v", i, r)
		}
	}
	var rejected = RunResult{Accepted: true}
	rejected.Merge(GateResult{Passed: false, Reason: "first rejection"})
	rejected.Merge(GateResult{Passed: true, Reason: "pass"})
	if rejected.Reason != "first rejection" || rejected.Accepted {
		t.Fatalf("first rejection lost: %+v", rejected)
	}
}

func TestMergeKeepsFirstRejectionDiagnostic(t *testing.T) {
	for _, first := range []string{"first detail", ""} {
		r := RunResult{Accepted: true}
		r.Merge(GateResult{Passed: true, Reason: "approved", Diagnostic: "stale"})
		if r.Diagnostic != "" {
			t.Fatal("diagnostic on approval")
		}
		r.Merge(GateResult{Reason: "first", Diagnostic: first})
		r.Merge(GateResult{Reason: "second", Diagnostic: "second detail"})
		r.Merge(GateResult{Passed: true})
		if r.Accepted || r.Reason != "first" || r.Diagnostic != first {
			t.Fatalf("mixed verdicts: %+v", r)
		}
	}
}
