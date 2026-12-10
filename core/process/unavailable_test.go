package process

import (
	"strings"
	"testing"
)

func TestUnavailableBindingDefault(t *testing.T) {
	if got := (GateBinding{}).UnavailablePolicy(); got != "escalate" {
		t.Fatalf("zero default = %q", got)
	}
	base := "process: {name: test}\ninitial: start\nstates:\n  - name: start\ngate_bindings:\n  - transition: {from: start, to: end}\n    gate: check\n"
	for _, value := range []string{"", "escalate", "fail", "pass"} {
		t.Run("value_"+value, func(t *testing.T) {
			input := base
			if value != "" {
				input += "    on_unavailable: " + value + "\n"
			}
			def, err := ParseProcessYAML([]byte(input))
			if err != nil {
				t.Fatal(err)
			}
			want := value
			if want == "" {
				want = "escalate"
			}
			if got := def.GateBindings[0].UnavailablePolicy(); got != want {
				t.Fatalf("got %q want %q", got, want)
			}
		})
	}
	for _, value := range []string{"null", "''", "true", "42", "[]", "{}", "unknown", "' pass '"} {
		if _, err := ParseProcessYAML([]byte(base + "    on_unavailable: " + value + "\n")); err == nil || !strings.Contains(err.Error(), "on_unavailable") {
			t.Errorf("value %s: %v", value, err)
		}
	}
}
