package service

import (
	"strings"
	"testing"
)

func TestValidateTaskWorkflow(t *testing.T) {
	const base = `process: {name: custom}
initial: working
states:
 - {name: working, executor_action: implement}
 - {name: inspect}
 - {name: delivered, terminal: true, terminal_kind: success}
 - {name: blocked, terminal: true, terminal_kind: failure}
transitions:
 - {from: working, to: [inspect, blocked]}
 - {from: inspect, to: [working, delivered]}
`
	projected := strings.Replace(base, "implement}", "implement, status_projection: in_progress}", 1)
	source := strings.Replace(projected, "transitions:", " - {name: in_progress}\ntransitions:", 1) + " - {from: delivered, to: [in_progress]}\n"
	for _, tc := range []struct{ name, raw, want string }{
		{"missing through passive cycle", base, "in_progress"},
		{"projection alone", projected, "in_progress"},
		{"invalid projection", strings.Replace(projected, "in_progress", "unknown", 1), "unknown"},
		{"source without success", source + " - {from: in_progress, to: [blocked]}\n", "legal success transition"},
		{"projected with source", source + " - {from: in_progress, to: [delivered]}\n", ""},
		{"renamed work", strings.ReplaceAll(strings.Replace(base, "[inspect, blocked]", "[inspect, blocked, delivered]", 1), "working", "in_progress"), ""},
		{"no executor", strings.Replace(base, ", executor_action: implement", "", 1), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			def, err := ParseValidatedProcess([]byte(tc.raw), tc.name)
			if err != nil {
				t.Fatal(err)
			}
			err = ValidateTaskWorkflow(def)
			if (tc.want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}
