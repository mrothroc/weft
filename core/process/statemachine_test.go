package process

import (
	"reflect"
	"testing"

	"wefthq.dev/weft/core/process/embedded"
)

func loadDefaultStateMachine(t *testing.T) *StateMachine {
	t.Helper()
	def, err := ParseProcessYAML(embedded.DefaultProcessYAML)
	if err != nil {
		t.Fatalf("failed to parse default YAML: %v", err)
	}
	return NewStateMachine(def)
}

func TestStateMachine_ValidTransition(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	// The default YAML has: todo -> [in_progress]
	if !sm.IsLegalTransition("todo", "in_progress") {
		t.Error("expected todo -> in_progress to be valid")
	}

	// The default YAML has: in_progress -> [completed, todo]
	if !sm.IsLegalTransition("in_progress", "completed") {
		t.Error("expected in_progress -> completed to be valid")
	}
	if !sm.IsLegalTransition("in_progress", "todo") {
		t.Error("expected in_progress -> todo to be valid")
	}

	// The default YAML has: completed -> [todo]
	if !sm.IsLegalTransition("completed", "todo") {
		t.Error("expected completed -> todo to be valid")
	}
}

func TestStateMachine_InvalidTransition(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	// todo -> completed is not a direct transition in the default YAML.
	if sm.IsLegalTransition("todo", "completed") {
		t.Error("expected todo -> completed to be invalid")
	}

	// completed -> in_progress is not defined.
	if sm.IsLegalTransition("completed", "in_progress") {
		t.Error("expected completed -> in_progress to be invalid")
	}
}

func TestStateMachine_SameStateTransition(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	for _, state := range []string{"todo", "in_progress", "completed", "cancelled"} {
		if sm.IsLegalTransition(state, state) {
			t.Errorf("expected %s -> %s (same state) to be invalid", state, state)
		}
	}
}

func TestStateMachine_UniversalTransition(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	// The default YAML has universal_transitions: [cancelled].
	// Every non-terminal state should be able to reach cancelled.
	for _, state := range []string{"todo", "in_progress"} {
		if !sm.IsLegalTransition(state, "cancelled") {
			t.Errorf("expected %s -> cancelled (universal) to be valid", state)
		}
	}
	if sm.IsLegalTransition("completed", "cancelled") {
		t.Error("expected terminal completed -> cancelled universal edge to be absent")
	}
}

func TestStateMachine_UniversalSameState(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	// cancelled -> cancelled should still be rejected (same-state rule).
	if sm.IsLegalTransition("cancelled", "cancelled") {
		t.Error("expected cancelled -> cancelled to be invalid (same-state)")
	}
}

func TestStateMachine_UnknownState(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	if sm.IsLegalTransition("nonexistent", "todo") {
		t.Error("expected unknown source state to be invalid")
	}
	if sm.IsLegalTransition("todo", "nonexistent") {
		t.Error("expected unknown target state to be invalid")
	}
	if sm.IsLegalTransition("nonexistent", "other") {
		t.Error("expected both unknown states to be invalid")
	}
}

func TestStateMachine_IsValidState(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	if !sm.IsValidState("todo") {
		t.Error("expected todo to be a declared state")
	}
	if sm.IsValidState("nonexistent") {
		t.Error("expected nonexistent to be rejected as undeclared")
	}
}

func TestStateMachine_IsLegalTransition(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	if !sm.IsLegalTransition("todo", "in_progress") {
		t.Error("expected todo -> in_progress to be legal")
	}
	if sm.IsLegalTransition("todo", "completed") {
		t.Error("expected todo -> completed to be illegal without an explicit transition")
	}
	if !sm.IsLegalTransition("todo", "cancelled") {
		t.Error("expected todo -> cancelled to be legal via universal transition")
	}
}

func TestStateMachine_States(t *testing.T) {
	sm := loadDefaultStateMachine(t)

	want := []string{"cancelled", "completed", "in_progress", "todo"}
	if got := sm.States(); !reflect.DeepEqual(got, want) {
		t.Fatalf("States() mismatch: got %v want %v", got, want)
	}

	got := sm.States()
	got[0] = "mutated"
	if reflect.DeepEqual(sm.States(), got) {
		t.Fatal("States() should return a defensive copy")
	}
}

func TestStateMachine_FullWorkflowYAML(t *testing.T) {
	// Use the richer workflow fixture from definition_test.go to verify the
	// state machine against a non-default process definition.
	def, err := ParseProcessYAML([]byte(validYAML))
	if err != nil {
		t.Fatalf("failed to parse validYAML: %v", err)
	}
	sm := NewStateMachine(def)

	// Spot-check explicit transitions.
	valid := []struct{ from, to string }{
		{"todo", "claimed"},
		{"todo", "blocked"},
		{"claimed", "in_progress"},
		{"claimed", "needs_design"},
		{"claimed", "todo"},
		{"claimed", "blocked"},
		{"in_progress", "completed"},
		{"in_progress", "blocked"},
		{"in_progress", "todo"},
		{"needs_design", "design_ready"},
		{"needs_design", "claimed"},
		{"design_ready", "ready_for_implementation"},
		{"design_ready", "needs_design"},
		{"ready_for_implementation", "claimed"},
		{"ready_for_implementation", "todo"},
		{"blocked", "todo"},
		{"completed", "todo"},
		{"cancelled", "todo"},
	}
	for _, tt := range valid {
		if !sm.IsLegalTransition(tt.from, tt.to) {
			t.Errorf("expected %s -> %s to be valid", tt.from, tt.to)
		}
	}

	// Universal: any state -> cancelled.
	nonTerminalStates := []string{
		"todo", "claimed", "needs_design", "design_ready",
		"ready_for_implementation", "in_progress", "blocked",
	}
	for _, s := range nonTerminalStates {
		if !sm.IsLegalTransition(s, "cancelled") {
			t.Errorf("expected %s -> cancelled (universal) to be valid", s)
		}
	}
	if sm.IsLegalTransition("completed", "cancelled") {
		t.Error("expected terminal completed -> cancelled universal edge to be absent")
	}

	// Invalid transitions.
	invalid := []struct{ from, to string }{
		{"todo", "completed"},
		{"todo", "in_progress"},
		{"blocked", "completed"},
		{"completed", "in_progress"},
	}
	for _, tt := range invalid {
		if sm.IsLegalTransition(tt.from, tt.to) {
			t.Errorf("expected %s -> %s to be invalid", tt.from, tt.to)
		}
	}

	// Same-state.
	for _, s := range append(nonTerminalStates, "completed") {
		if sm.IsLegalTransition(s, s) {
			t.Errorf("expected %s -> %s (same state) to be invalid", s, s)
		}
	}
}

func TestStateMachineGenericStatuses(t *testing.T) {
	// Verify StateMachine works with non-domain status values via StatusConfig.
	// This uses a data-pipeline domain: raw -> processed -> verified -> archived.
	cfg := StatusConfig{
		States: []string{"raw", "processed", "verified", "archived", "rejected"},
		Transitions: map[string][]string{
			"raw":       {"processed"},
			"processed": {"verified", "raw"},
			"verified":  {"archived"},
		},
		Universal: []string{"rejected"},
	}
	sm := NewStateMachineFromConfig(cfg)

	t.Run("valid explicit transitions", func(t *testing.T) {
		valid := []struct{ from, to string }{
			{"raw", "processed"},
			{"processed", "verified"},
			{"processed", "raw"},
			{"verified", "archived"},
		}
		for _, tt := range valid {
			if !sm.IsLegalTransition(tt.from, tt.to) {
				t.Errorf("expected %s -> %s to be valid", tt.from, tt.to)
			}
		}
	})

	t.Run("invalid explicit transitions", func(t *testing.T) {
		invalid := []struct{ from, to string }{
			{"raw", "verified"},
			{"raw", "archived"},
			{"processed", "archived"},
			{"verified", "raw"},
			{"archived", "raw"},
			{"archived", "verified"},
		}
		for _, tt := range invalid {
			if sm.IsLegalTransition(tt.from, tt.to) {
				t.Errorf("expected %s -> %s to be invalid", tt.from, tt.to)
			}
		}
	})

	t.Run("universal transitions to rejected", func(t *testing.T) {
		for _, state := range []string{"raw", "processed", "verified", "archived"} {
			if !sm.IsLegalTransition(state, "rejected") {
				t.Errorf("expected %s -> rejected (universal) to be valid", state)
			}
		}
	})

	t.Run("same-state rejection", func(t *testing.T) {
		for _, state := range []string{"raw", "processed", "verified", "archived", "rejected"} {
			if sm.IsLegalTransition(state, state) {
				t.Errorf("expected %s -> %s (same state) to be invalid", state, state)
			}
		}
	})

	t.Run("unknown state rejection", func(t *testing.T) {
		if sm.IsLegalTransition("unknown", "raw") {
			t.Error("expected unknown source state to be invalid")
		}
		if sm.IsLegalTransition("raw", "unknown") {
			t.Error("expected unknown target state to be invalid")
		}
	})
}

func TestStateMachineFromConfig_EmptyConfig(t *testing.T) {
	sm := NewStateMachineFromConfig(StatusConfig{})

	if sm.IsLegalTransition("a", "b") {
		t.Error("expected empty config to reject all transitions")
	}
}

func TestStateMachine_NilUniversal(t *testing.T) {
	// A definition with no universal transitions should still work.
	def := &ProcessDefinition{
		States: map[string]State{
			"a": {Name: "a"},
			"b": {Name: "b"},
		},
		Transitions: map[string][]string{
			"a": {"b"},
		},
	}
	sm := NewStateMachine(def)

	if !sm.IsLegalTransition("a", "b") {
		t.Error("expected a -> b to be valid")
	}
	if sm.IsLegalTransition("b", "a") {
		t.Error("expected b -> a to be invalid")
	}
}
