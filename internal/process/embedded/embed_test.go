package embedded_test

import (
	"testing"
	"time"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/process/embedded"
)

func TestDefaultProcessEmbedded(t *testing.T) {
	t.Run("yaml is non-empty", func(t *testing.T) {
		if len(embedded.DefaultProcessYAML) == 0 {
			t.Fatal("DefaultProcessYAML is empty")
		}
	})

	t.Run("parses as valid ProcessDefinition", func(t *testing.T) {
		def, err := process.ParseProcessYAML(embedded.DefaultProcessYAML)
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if def == nil {
			t.Fatal("ParseProcessYAML returned nil definition")
		}
	})

	t.Run("has 4 states", func(t *testing.T) {
		def, err := process.ParseProcessYAML(embedded.DefaultProcessYAML)
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if got := len(def.States); got != 4 {
			t.Fatalf("expected 4 states, got %d", got)
		}
		for _, name := range []string{"todo", "in_progress", "completed", "cancelled"} {
			if _, ok := def.States[name]; !ok {
				t.Fatalf("missing state %q", name)
			}
		}
	})

	t.Run("initial state is todo", func(t *testing.T) {
		def, err := process.ParseProcessYAML(embedded.DefaultProcessYAML)
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		if def.Initial != "todo" {
			t.Fatalf("expected initial state %q, got %q", "todo", def.Initial)
		}
	})

	t.Run("has 2 terminal states", func(t *testing.T) {
		def, err := process.ParseProcessYAML(embedded.DefaultProcessYAML)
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

	t.Run("claim_timeout is 30m", func(t *testing.T) {
		def, err := process.ParseProcessYAML(embedded.DefaultProcessYAML)
		if err != nil {
			t.Fatalf("ParseProcessYAML failed: %v", err)
		}
		expected := 30 * time.Minute
		if def.Params.ClaimTimeout != expected {
			t.Fatalf("expected claim_timeout %v, got %v", expected, def.Params.ClaimTimeout)
		}
	})
}

// TestSoftwareEngineeringProcess was moved to
// plugins/weft-local/workflows/software_engineering_process_test.go
// as part of the R2 core-purity lockdown.
// The test verifies the plugin-owned software-engineering YAML structure
// and belongs next to the workflow data it tests.
