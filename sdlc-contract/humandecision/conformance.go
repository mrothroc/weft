// Package humandecision publishes the portable behavioral contract for human
// decisions. Providers translate observations from their own tools and stores.
package humandecision

import (
	"reflect"
	"regexp"
)

const (
	Version          = 1
	Capability       = "storage:human-decisions-v1"
	OptionKeyPattern = `^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`
)

var keyPattern = regexp.MustCompile(OptionKeyPattern)

func ValidateOptionKey(key string) bool { return keyPattern.MatchString(key) }

// Scenario contains only inputs. The operation sequence for each ID is in
// the Plugin authors table. Each case starts with a fresh project.
type Scenario struct {
	ID, Question, Note string
	Options            []Option
}

type Option struct{ Key, Label string }

// Observation is evidence, independent of the provider's wire encoding.
// Codes are in operation order, with a slash before a required error kind.
// Counts are durable totals for the subject under test.
type Observation struct {
	Codes                                     []string
	Version                                   int
	State                                     string
	Keys                                      []string
	Option, Note, DecidedBy                   string
	AwaitState, AwaitOption                   string
	Timeouts                                  []bool
	AuditCount, KnowledgeCount, RedirectCount int
	ForeignCount, PendingCount                int
	Identified, Attributed, Timestamped       bool
	SameReceipt, Linked, Ordered, Unchanged   bool
}

type ConformanceT interface {
	Helper()
	Fatalf(string, ...any)
}
type Adapter interface {
	Observe(ConformanceT, Scenario) Observation
}

const conflict = "CONFLICT/decision_answer_conflict"

func cases() []struct {
	id   string
	want Observation
} {
	return []struct {
		id   string
		want Observation
	}{
		{"version", Observation{Codes: []string{"FAILED_PRECONDITION"}, Version: Version, PendingCount: 1}},
		{"create", Observation{State: "pending", Keys: []string{"first", "second"}, Identified: true, Attributed: true, Timestamped: true}},
		{"invalid", Observation{Codes: []string{"INVALID_PARAMS", "INVALID_PARAMS", "INVALID_PARAMS", "INVALID_PARAMS", "INVALID_PARAMS", "INVALID_PARAMS"}}},
		{"scoped-list", Observation{Keys: []string{"project", "run"}, Ordered: true}},
		{"bad-answer", Observation{Codes: []string{"NOT_FOUND", "INVALID_PARAMS", "INVALID_PARAMS", "INVALID_PARAMS"}, Unchanged: true}},
		{"wait-answer", Observation{State: "answered", Option: "second", Note: "check totals", DecidedBy: "human", AwaitState: "answered", AwaitOption: "second", Identified: true, Attributed: true, Timestamped: true, SameReceipt: true, Linked: true}},
		{"wait-timeout", Observation{Timeouts: []bool{true, true}, State: "pending", Codes: []string{"cancelled"}, Unchanged: true}},
		{"replay", Observation{SameReceipt: true, AuditCount: 1, KnowledgeCount: 1}},
		{"conflict", Observation{Codes: []string{conflict, conflict}, Unchanged: true, KnowledgeCount: 1}},
		{"race", Observation{Codes: []string{"OK", conflict}, State: "answered", AuditCount: 1, KnowledgeCount: 1, SameReceipt: true}},
		{"cancel", Observation{State: "cancelled", SameReceipt: true, AwaitState: "cancelled", Codes: []string{conflict, conflict}}},
		{"knowledge", Observation{Linked: true, Option: "second", KnowledgeCount: 1}},
		{"run", Observation{State: "answered", Identified: true, SameReceipt: true, RedirectCount: 1, AuditCount: 1, KnowledgeCount: 1}},
		{"protected-run", Observation{Codes: []string{"FAILED_PRECONDITION", "refused"}, Unchanged: true}},
		{"legacy", Observation{State: "answered", Attributed: true, Unchanged: true, Codes: []string{conflict}}},
		{"interrupted", Observation{Codes: []string{"refused"}, State: "answered", Unchanged: true, KnowledgeCount: 1, AuditCount: 1}},
	}
}

// RunConformance runs every case as a separate provider subtest. The generic
// bound allows *testing.T without importing testing in a production package.
func RunConformance[T interface {
	ConformanceT
	Run(string, func(T)) bool
}](t T, adapter Adapter) {
	t.Helper()
	if adapter == nil {
		t.Fatalf("human decision conformance requires an adapter")
		return
	}
	seen := map[string]bool{}
	for _, tc := range cases() {
		if tc.id == "" || seen[tc.id] {
			t.Fatalf("invalid or duplicate scenario %q", tc.id)
			return
		}
		seen[tc.id] = true
		t.Run(tc.id, func(t T) {
			in := Scenario{ID: tc.id, Question: "Where should imports land?", Note: "check totals", Options: []Option{{"first", "Direct"}, {"second", "Stage"}}}
			if got := adapter.Observe(t, in); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("%s: observed %+v, want %+v", tc.id, got, tc.want)
			}
		})
	}
	if len(seen) != 16 {
		t.Fatalf("human decision conformance ran %d cases, want 16", len(seen))
	}
}
