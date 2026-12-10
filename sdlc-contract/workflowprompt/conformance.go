package workflowprompt

import (
	"embed"
	"fmt"
	"reflect"
	"strings"
)

//go:embed testdata/*.golden
var goldens embed.FS

type ConformanceT interface {
	Helper()
	Run(string, func(ConformanceT)) bool
	Errorf(string, ...any)
	Fatalf(string, ...any)
}
type Observation struct {
	Instructions []string
	SelectedIDs  []string
	Error        string
}
type Adapter interface {
	Observe(ConformanceT, Scenario) Observation
}

// RunConformance owns the case loop and checks bytes independently of IDs.
// It recognizes the three pinned instruction contracts, not arbitrary paraphrases.
func RunConformance(t ConformanceT, a Adapter) map[string]Observation {
	t.Helper()
	return runCases(t, a, table(), CaseIDs())
}
func runCases(t ConformanceT, a Adapter, rows []tableRow, required []string) map[string]Observation {
	t.Helper()
	if len(rows) == 0 {
		t.Fatalf("workflowprompt conformance table is empty")
		return nil
	}
	if nilAdapter(a) {
		t.Fatalf("workflowprompt conformance adapter is nil")
		return nil
	}
	seen := map[string]bool{}
	for _, r := range rows {
		if r.ID == "" || seen[r.ID] {
			t.Fatalf("blank or duplicate case ID %q", r.ID)
			return nil
		}
		seen[r.ID] = true
	}
	out := map[string]Observation{}
	for _, r := range rows {
		t.Run(r.ID, func(st ConformanceT) { got := a.Observe(st, r.Scenario); out[r.ID] = got; check(st, r, got) })
	}
	for _, id := range required {
		if _, ok := out[id]; !ok {
			t.Errorf("case %s was never executed", id)
		}
	}
	for id := range out {
		if !contains(required, id) {
			t.Errorf("unexpected executed case %s", id)
		}
	}
	return out
}

// AssertCase checks a separately captured baseline observation. Consumers must
// also run RunConformance; this helper does not certify table completeness.
func AssertCase(t ConformanceT, id string, got Observation) {
	t.Helper()
	for _, r := range table() {
		if r.ID == id {
			check(t, r, got)
			return
		}
	}
	t.Fatalf("unknown prompt case %s", id)
}
func check(t ConformanceT, r tableRow, got Observation) {
	t.Helper()
	if got.Error != "" {
		t.Errorf("case %s: renderer error: %s", r.ID, got.Error)
	}
	if len(got.Instructions) != r.want.deliveries {
		t.Errorf("case %s: delivered %d prompts, want %d", r.ID, len(got.Instructions), r.want.deliveries)
	}
	for i, text := range got.Instructions {
		if (r.Scenario.State == "needs_design" || r.Scenario.State == "design_ready") && strings.Contains(text, "weft designs") {
			t.Errorf("case %s: engine-run design command", r.ID)
		}
		if strings.TrimSpace(text) == "" {
			t.Errorf("case %s: empty delivered observation %d", r.ID, i)
			continue
		}
		flags := []struct {
			name    string
			enabled bool
			markers []string
		}{
			{"design-attestation", r.want.attest, []string{"neither the author nor the task claimant", "new independent attestation"}},
			{"local-commit", r.want.commit, []string{namedResultFixtureLine()}},
			{"no-change", r.want.noChange, []string{"<weft-no-change>", "</weft-no-change>", "final 65536", "encoded payload 16384", "If you changed the task's files, summarize the committed result and checks performed, and do not print a no-change block.", "Use exactly one block at the end of completed stdout.", "marker must be on a line by itself with nothing else on that line, including", "no leading or trailing spaces or tabs. Only whitespace may follow the block."}},
		}
		for _, flag := range flags {
			relevant := flag.name == "local-commit" ||
				(flag.name == "design-attestation" && r.Scenario.State == "needs_design") ||
				(flag.name == "no-change" && (r.Scenario.State == "in_progress" || r.Scenario.State == "implement_design"))
			if flag.enabled && relevant {
				for _, marker := range flag.markers {
					if !strings.Contains(text, marker) {
						t.Errorf("case %s: missing instruction %s in delivery %d (%q)", r.ID, flag.name, i, marker)
					}
				}
			}
			if !flag.enabled {
				for _, marker := range flag.markers {
					if strings.Contains(text, marker) {
						t.Errorf("case %s: unsupported instruction %s in delivery %d (%q)", r.ID, flag.name, i, marker)
						break
					}
				}
			}
		}
		want := strings.TrimSpace(strings.ReplaceAll(expected(r), "{task_id}", r.Scenario.TaskID))
		if strings.TrimSpace(text) != want {
			t.Errorf("case %s: instruction content differs from golden at byte %d (delivery %d)", r.ID, firstDifference(strings.TrimSpace(text), want), i)
		}
	}
}
func expected(r tableRow) string {
	prefix := ""
	if r.want.commit {
		prefix = namedResultFixtureLine() + "\n"
	}
	if r.Scenario.State == "design_ready" {
		return prefix + golden("independent-review")
	}
	if r.Scenario.State == "needs_design" {
		if r.want.attest {
			return prefix + golden("design-supported")
		}
		return prefix + golden("design-neutral")
	}
	if r.want.noChange {
		return golden("implementation-supported")
	}
	return prefix + golden("implementation-neutral")
}

func namedResultFixtureLine() string {
	line, _, _ := strings.Cut(golden("implementation-supported"), "\n")
	return line
}
func golden(name string) string {
	b, e := goldens.ReadFile("testdata/" + name + ".golden")
	if e != nil {
		panic(fmt.Sprintf("missing prompt golden: %v", e))
	}
	return string(b)
}
func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
func firstDifference(a, b string) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) < len(b) {
		return len(a)
	}
	return len(b)
}

func nilAdapter(a Adapter) bool {
	if a == nil {
		return true
	}
	v := reflect.ValueOf(a)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan, reflect.Interface:
		return v.IsNil()
	}
	return false
}
