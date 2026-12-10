package process

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func executionFixture(block string) string {
	return "process: {name: opaque, version: '1'}\ninitial: alpha\nstates:\n  - name: alpha\n    executor_action: compose\n    execution: " + block + "\n  - name: beta\n    executor_action: apply\n    execution: {session_affinity: alpha}\n  - name: omega\n    terminal: true\n    terminal_kind: success\ntransitions:\n  - {from: alpha, to: [beta]}\n  - {from: beta, to: [omega]}\n"
}

func TestExecutionBlockValidation(t *testing.T) {
	for _, block := range []string{
		"null", "[]", "{unknown: x}", "{engine: ''}", "{engine: 7}",
		"{options: {effort: 7}}", "{options: {effort: null}}", "{options: []}",
		"{session_affinity: missing}", "{session_affinity: beta}",
		"{session_affinity: alpha, independent_of: alpha}", "{independent_of: missing}",
		"{context_transfer: mystery}", "{fallback_models: [x]}",
		"{capacity_fallback: {unknown: 2}}", "{model: null}",
	} {
		t.Run(block, func(t *testing.T) {
			if _, err := ParseProcessYAML([]byte(executionFixture(block))); err == nil {
				t.Fatal("execution declaration was silently accepted")
			}
		})
	}
	for _, change := range []struct{ old, new string }{
		{"executor_action: compose", "terminal: false"},
		{"session_affinity: alpha", "session_affinity: beta"},
	} {
		text := strings.Replace(executionFixture("{session_affinity: alpha}"), change.old, change.new, 1)
		if _, err := ParseProcessYAML([]byte(text)); err == nil {
			t.Errorf("invalid anchor accepted: %s", text)
		}
	}
}

func TestExecutionBlockRetainsSettings(t *testing.T) {
	def, err := ParseProcessYAML([]byte(executionFixture("{engine: native, model: 'fixture:high', options: {model_reasoning_effort: high}, session_affinity: alpha, context_transfer: none}")))
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(def.States["alpha"])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"execution:", "engine: native", "model: fixture:high", "model_reasoning_effort: high", "session_affinity: alpha", "context_transfer: none"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("settings lost %q: %s", want, data)
		}
	}
}
