package fixture

import (
	"testing"

	"wefthq.dev/weft/core/process"
)

// TestDeliveryProcessYAML_ParsesWithExpectedTopology locks the fixture
// contract consumers rely on: the YAML parses, carries the advertised name,
// and declares the states, gates, and escalation rules host tests bind to.
func TestDeliveryProcessYAML_ParsesWithExpectedTopology(t *testing.T) {
	def, err := process.ParseProcessYAML(DeliveryProcessYAML)
	if err != nil {
		t.Fatalf("ParseProcessYAML: %v", err)
	}
	if def.Name != DeliveryProcessName {
		t.Fatalf("process name = %q, want %q", def.Name, DeliveryProcessName)
	}

	for _, state := range []string{
		"todo", "claimed", "needs_draft", "draft_ready", "ready_for_assembly",
		"assembling", "checked", "reviewing", "waiting_for_human", "escalated",
		"blocked", "completed", "cancelled",
	} {
		if _, ok := def.States[state]; !ok {
			t.Errorf("state %q missing from fixture process", state)
		}
	}

	for _, gateName := range []string{"draft_review", "quality_review", "final_check", "intake_check", "clean_check"} {
		if _, ok := def.Gates[gateName]; !ok {
			t.Errorf("gate %q missing from fixture process", gateName)
		}
	}

	if got := def.States["needs_draft"].ExecutorAction; got != "draft" {
		t.Errorf("needs_draft executor_action = %q, want draft", got)
	}
	if got := def.States["assembling"].ExecutorAction; got != "assemble" {
		t.Errorf("assembling executor_action = %q, want assemble", got)
	}
	if !def.States["completed"].Terminal {
		t.Error("completed must be terminal")
	}

	var qualityRule bool
	for _, rule := range def.Escalations {
		if rule.Gate == "quality_review" && rule.AfterAttempts == 3 && rule.Need == "debugging" {
			qualityRule = true
		}
	}
	if !qualityRule {
		t.Error("missing quality_review escalation rule (after_attempts=3, need=debugging)")
	}
}
