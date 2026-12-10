package workflows

import (
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/process"
)

func TestSoftwareEngineeringCompletionHintRetainsLocalResult(t *testing.T) {
	staged, err := os.ReadFile("../../../internal/plugin/bundled/staged/weft-local/workflows/software-engineering.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		name string
		yaml []byte
	}{
		{"canonical", MustRead("software-engineering")},
		{"staged", staged},
	} {
		t.Run(source.name, func(t *testing.T) {
			def, err := process.ParseProcessYAML(source.yaml)
			if err != nil {
				t.Fatal(err)
			}
			hint := def.Hints["transition.completed"]
			for _, phrase := range []string{"changes committed locally on the retained branch", "Do not push or publish externally", "coordinator or operator handles integration"} {
				if !strings.Contains(hint, phrase) {
					t.Errorf("completion hint missing %q: %s", phrase, hint)
				}
			}
			if strings.Contains(strings.ToLower(hint), "committed and pushed") {
				t.Errorf("completion hint requires a push: %s", hint)
			}
		})
	}
}

// TestSoftwareEngineeringProcess pins structural invariants of the
// software-engineering YAML. Moved here from internal/process/embedded/embed_test.go
// as part of the R2 core-purity lockdown so host packages
// stay free of plugin imports.
func TestSoftwareEngineeringProcess(t *testing.T) {
	t.Run("yaml is non-empty", func(t *testing.T) {
		if len(MustRead("software-engineering")) == 0 {
			t.Fatal("SoftwareEngineeringProcessYAML is empty")
		}
	})

	t.Run("parses as valid ProcessDefinition", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if def == nil {
			t.Fatal("ParseProcessYAML returned nil definition")
		}
	})

	t.Run("public statuses and internal routes", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		expectedStates := []string{
			"todo", "claimed", "needs_design", "design_ready",
			"ready_for_implementation", "in_progress", "verified", "reviewing",
			"waiting_for_human", "escalated", "completed", "cancelled", "blocked",
		}
		for _, name := range expectedStates {
			if state, ok := def.States[name]; !ok || state.StatusProjection != "" {
				t.Fatalf("missing public status state %q or marked as route", name)
			}
		}
		expectedRoutes := map[string]string{
			"design_resume":    "ready_for_implementation",
			"design_claimed":   "claimed",
			"implement_design": "in_progress",
		}
		publicCount, routeCount := 0, 0
		for name, state := range def.States {
			if state.StatusProjection == "" {
				publicCount++
				continue
			}
			routeCount++
			if want, ok := expectedRoutes[name]; !ok || state.StatusProjection != want {
				t.Errorf("unexpected route projection %q -> %q", name, state.StatusProjection)
			}
		}
		if publicCount != len(expectedStates) || routeCount != len(expectedRoutes) {
			t.Fatalf("public statuses=%d, want %d; routes=%d, want %d", publicCount, len(expectedStates), routeCount, len(expectedRoutes))
		}
	})

	t.Run("has 6 gates", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if got := len(def.Gates); got != 6 {
			t.Fatalf("expected 6 gates, got %d", got)
		}
		for _, name := range []string{
			"design_review",
			"code_review",
			"plan_review",
			"verification",
			"acceptance_check",
			"review_clean",
		} {
			if _, ok := def.Gates[name]; !ok {
				t.Fatalf("missing gate %q", name)
			}
		}
	})

	t.Run("has at least 10 hint keys", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if got := len(def.Hints); got < 10 {
			t.Fatalf("expected at least 10 hint keys, got %d", got)
		}
	})

	t.Run("hint values contain task_id where applicable", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		// These hints should reference {task_id} because they guide task-specific actions.
		taskIDHints := []string{
			"task.create",
			"task.claim",
			"design.store",
			"design_review.approved",
			"design_review.needs_revision",
			"review_clean.approved",
			"code_review.needs_revision",
			"transition.blocked",
		}
		for _, key := range taskIDHints {
			hint, ok := def.Hints[key]
			if !ok {
				t.Fatalf("missing hint %q", key)
			}
			if !strings.Contains(hint, "{task_id}") {
				t.Fatalf("hint %q does not contain {task_id}: %s", key, hint)
			}
		}
	})

	t.Run("claim_timeout is 30m", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		expected := 30 * time.Minute
		if def.Params.ClaimTimeout != expected {
			t.Fatalf("expected claim_timeout %v, got %v", expected, def.Params.ClaimTimeout)
		}
	})

	t.Run("initial state is todo", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if def.Initial != "todo" {
			t.Fatalf("expected initial state %q, got %q", "todo", def.Initial)
		}
	})

	t.Run("has 2 terminal states", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		var terminals []string
		for name, s := range def.States {
			if s.Terminal {
				terminals = append(terminals, name)
			}
		}
		if len(terminals) != 2 {
			t.Fatalf("expected 2 terminal states, got %d: %v", len(terminals), terminals)
		}
	})

	t.Run("poison_task_escalation is true", func(t *testing.T) {
		def, err := process.ParseProcessYAML(MustRead("software-engineering"))
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if !def.Params.PoisonTaskEscalation {
			t.Fatal("expected poison_task_escalation to be true")
		}
	})
}
