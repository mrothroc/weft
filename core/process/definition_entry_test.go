package process

import "testing"

func TestFirstValidTarget(t *testing.T) {
	for _, tc := range []struct {
		name, from, preferred, want string
		targets, universal          []string
	}{
		{name: "preferred_before_ordered_edges", from: "entry", preferred: "done", want: "done", targets: []string{"work", "done"}},
		{name: "ordered_fallback", from: "entry", preferred: "absent", want: "work", targets: []string{"work", "done"}},
		{name: "swapped_order", from: "entry", want: "done", targets: []string{"done", "work"}},
		{name: "universal_preferred", from: "entry", preferred: "done", want: "done", targets: []string{"work"}, universal: []string{"done"}},
		{name: "skip_invalid_and_self", from: "entry", want: "work", targets: []string{"absent", "entry", "work"}},
		{name: "no_legal_target", from: "entry", targets: []string{"absent", "entry"}},
		{name: "unknown_source", from: "absent", preferred: "done", targets: []string{"work"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def := &ProcessDefinition{States: map[string]State{"entry": {Name: "entry"}, "work": {Name: "work", ExecutorAction: "execute"}, "done": {Name: "done", Terminal: true}}, Transitions: map[string][]string{tc.from: tc.targets}, Universal: tc.universal}
			got, ok := FirstValidTarget(def, NewStateMachine(def), tc.from, tc.preferred)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("FirstValidTarget = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.want != "")
			}
		})
	}
}
