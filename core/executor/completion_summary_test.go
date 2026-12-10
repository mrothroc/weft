package executor

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestCompletionSummaryJSON(t *testing.T) {
	for _, raw := range []string{`{}`, `{"completion":{"scope":"current_run"}}`, `{"completion":{"gate_evaluations":0,"revisions":0,"scope":"current_run"}}`, `{"completion":{"gate_evaluations":3,"revisions":2,"disposition":"APPROVED"}}`} {
		t.Run(raw, func(t *testing.T) {
			var result RunResult
			if err := json.Unmarshal([]byte(raw), &result); err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var want, got map[string]any
			if err := json.Unmarshal([]byte(raw), &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got["completion"], want["completion"]) {
				t.Fatalf("completion round trip=%v, want %v", got["completion"], want["completion"])
			}
		})
	}
}

// TestFormatCompletionSummary mirrors the pool task source's completion prose.
// It moved here with the formatter so both placements share one owner.
func TestFormatCompletionSummary(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"absent", `{}`, "completed"},
		{"workflow", `{"completion":{"gate_evaluations":3,"revisions":1,"scope":"current_run"}}`, "completed: 3 gate evaluations, 1 revisions (this run)"},
		{"zero", `{"completion":{"gate_evaluations":0,"revisions":0,"scope":"current_run"}}`, "completed: 0 gate evaluations, 0 revisions (this run)"},
		{"partial", `{"completion":{"revisions":0,"scope":"current_run"}}`, "completed: 0 revisions (this run)"},
		{"resume", `{"completion":{"scope":"checkpoint_resume"}}`, "completed (this run; counts unavailable)"},
		{"unknown_run", `{"completion":{"scope":"current_run"}}`, "completed (this run; counts unavailable)"},
		{"precedence", `{"metrics":{"gate_evaluations":42,"disposition":"APPROVED"},"revision_count":42,"completion":{"gate_evaluations":0}}`, "completed: 0 gate evaluations"},
		{"runtime_unchanged", `{"metrics":{"gate_evaluations":3,"disposition":"APPROVED"},"revision_count":2}`, "completed: 3 gate evaluations, 2 revisions, disposition=APPROVED"},
		{"runtime_zero", `{"metrics":{"disposition":"APPROVED"}}`, "completed: 0 gate evaluations, 0 revisions, disposition=APPROVED"},
		{"legacy_partial", `{"revision_count":2}`, "completed: 2 revisions"},
		{"legacy_gate", `{"metrics":{"gate_evaluations":2}}`, "completed: 2 gate evaluations"},
		{"blank", `{"completion":{"disposition":"  "}}`, "completed"},
		{"explicit_runtime", `{"completion":{"gate_evaluations":3,"revisions":2,"disposition":"APPROVED"}}`, "completed: 3 gate evaluations, 2 revisions, disposition=APPROVED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result RunResult
			if err := json.Unmarshal([]byte(tc.raw), &result); err != nil {
				t.Fatal(err)
			}
			if got := FormatCompletionSummary(result); got != tc.want {
				t.Fatalf("summary=%q, want %q", got, tc.want)
			}
		})
	}
}
