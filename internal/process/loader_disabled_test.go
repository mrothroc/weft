package process

import (
	"context"
	"strings"
	"testing"
)

// TestLoadWithOptions_DisabledExcludesInternalSoftwareEngineering pins the
// contract for the explicit-provider path: when no provider supplies
// "software-engineering", the loader refuses to substitute an internal copy.
func TestLoadWithOptions_DisabledExcludesInternalSoftwareEngineering(t *testing.T) {
	tmpDir := t.TempDir()
	disabled := map[string]struct{}{"weft-local": {}}

	_, err := LoadWithOptions(
		context.Background(),
		tmpDir,
		"software-engineering",
		nil,
		LoadOptions{Disabled: disabled},
	)
	if err == nil {
		t.Fatal("LoadWithOptions(software-engineering) with weft-local disabled should fail")
	}
	if !strings.Contains(err.Error(), "unknown bundled process") {
		t.Errorf("expected unknown-bundled-process error, got: %v", err)
	}
}

// TestLoadWithOptions_DisabledKeepsCoreDefault verifies that the core-owned
// `default` Tier-4 fallback is unaffected by weft-local being disabled.
func TestLoadWithOptions_DisabledKeepsCoreDefault(t *testing.T) {
	tmpDir := t.TempDir()
	disabled := map[string]struct{}{"weft-local": {}}

	def, err := LoadWithOptions(
		context.Background(),
		tmpDir,
		"default",
		nil,
		LoadOptions{Disabled: disabled},
	)
	if err != nil {
		t.Fatalf("LoadWithOptions(default) with weft-local disabled should succeed: %v", err)
	}
	if def == nil {
		t.Fatal("expected non-nil ProcessDefinition for default")
	}
}

// TestLoadWithProvider_BackwardCompat ensures the legacy entry point still
// resolves software-engineering when an explicit provider supplies it.
// (Prior to R2 this relied on a side-effect import of plugins/weft-local/workflows
// that registered the workflow globally; the test now supplies the YAML directly
// so the host package stays free of plugin imports.)
func TestLoadWithProvider_BackwardCompat(t *testing.T) {
	tmpDir := t.TempDir()
	provider := NewProcessProviderFromMap(map[string][]byte{
		"software-engineering": softwareEngineeringProcessYAML(),
	})
	def, err := LoadWithProvider(
		context.Background(),
		tmpDir,
		"software-engineering",
		provider,
	)
	if err != nil {
		t.Fatalf("LoadWithProvider(software-engineering) without disabled set: %v", err)
	}
	if def == nil || def.Name == "" {
		t.Error("expected a parsed software-engineering process")
	}
}
