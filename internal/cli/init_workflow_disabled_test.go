package cli

import (
	"errors"
	"strings"
	"testing"
)

// TestDefaultWorkflowYAML_DisabledReturnsTypedError pins the established
// behavior: when weft-local is in plugins_disabled, `weft init` (and `weft
// workflow show/reset`) must NOT silently extract the bundled workflow.
// defaultWorkflowYAML returns the typed errDefaultWorkflowDisabled so callers
// can decide between aborting or skipping silently.
func TestDefaultWorkflowYAML_DisabledReturnsTypedError(t *testing.T) {
	tmpDir := t.TempDir()
	disabled := map[string]struct{}{"weft-local": {}}

	_, err := defaultWorkflowYAML(tmpDir, disabled)
	if err == nil {
		t.Fatal("defaultWorkflowYAML with weft-local disabled should fail")
	}
	if !errors.Is(err, errDefaultWorkflowDisabled) {
		t.Errorf("expected errDefaultWorkflowDisabled, got: %v", err)
	}
}

// TestDefaultWorkflowYAML_EnabledReturnsSoftwareEngineering verifies the
// default-config path keeps current behavior — extraction succeeds and the
// returned bytes parse as the software-engineering YAML header.
func TestDefaultWorkflowYAML_EnabledReturnsSoftwareEngineering(t *testing.T) {
	tmpDir := t.TempDir()
	got, err := defaultWorkflowYAML(tmpDir, nil)
	if err != nil {
		t.Fatalf("defaultWorkflowYAML with default config: %v", err)
	}
	if !strings.Contains(string(got), "name: software-engineering") {
		t.Errorf("expected software-engineering YAML header in returned bytes, got first 200 bytes: %q", firstBytes(got, 200))
	}
}

func firstBytes(b []byte, n int) string {
	if len(b) < n {
		return string(b)
	}
	return string(b[:n])
}
