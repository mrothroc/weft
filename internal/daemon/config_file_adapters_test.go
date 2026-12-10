package daemon

import (
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
)

// TestExecutorPreset_OnlyRegisteredAdaptersAreOffered is the regression test for
// the offered-but-unregistered executor: `weft init` and `enabled_executors`
// used to accept "gemini" although no adapter factory for it exists, so the
// written daemon.yaml was silently dropped at load ("unknown adapter
// \"gemini\""). The offered set must be a function of the adapter registry.
func TestExecutorPreset_OnlyRegisteredAdaptersAreOffered(t *testing.T) {
	for _, name := range []string{"gemini", "stdio", "", "gpt"} {
		if def, ok := ExecutorPreset(name); ok {
			t.Errorf("ExecutorPreset(%q) = %+v, true; want false (adapter not registered)", name, def)
		}
	}
	for _, name := range executor.BuiltinAdapterNames {
		def, ok := ExecutorPreset(name)
		if !ok {
			t.Errorf("ExecutorPreset(%q) = _, false; want a preset", name)
			continue
		}
		if def.Adapter != name {
			t.Errorf("ExecutorPreset(%q).Adapter = %q, want %q", name, def.Adapter, name)
		}
	}
}

// TestEnabledExecutors_UnknownNameListsRegisteredAdapters pins the error text:
// it must name only adapters that are actually registered, so the suggestion
// can never itself be a dead entry.
func TestEnabledExecutors_UnknownNameListsRegisteredAdapters(t *testing.T) {
	for _, input := range []string{
		"enabled_executors:\n  - gemini\n",
		"enabled_executors: [gemini]\n",
	} {
		_, _, err := parseConfigData([]byte(input))
		if err == nil {
			t.Fatalf("parseConfigData(%q) accepted an unregistered preset", input)
		}
		msg := err.Error()
		if !strings.Contains(msg, "unknown preset") {
			t.Errorf("error %q does not say which name was unknown", msg)
		}
		if !strings.Contains(msg, executor.SupportedAdaptersHint()) {
			t.Errorf("error %q does not list the registered adapters (%q)", msg, executor.SupportedAdaptersHint())
		}
		suggested := msg
		if i := strings.Index(msg, "supported: "); i >= 0 {
			suggested = msg[i+len("supported: "):]
		}
		for _, dead := range []string{"gemini", "stdio"} {
			if strings.Contains(suggested, dead) {
				t.Errorf("error %q suggests unregistered adapter %q", msg, dead)
			}
		}
	}
}

// TestGeneratedDefaultYAML_AdvertisesOnlyRegisteredAdapters pins the generated
// daemon.yaml header: the hand-written "Supported adapters" line used to list
// "stdio" (and older revisions "gemini"), neither of which the host registers.
func TestGeneratedDefaultYAML_AdvertisesOnlyRegisteredAdapters(t *testing.T) {
	rendered, err := generateDefaultYAML()
	if err != nil {
		t.Fatalf("generateDefaultYAML: %v", err)
	}
	wantLine := "# Supported adapters: " + executor.SupportedAdaptersHint()
	if !strings.Contains(rendered, wantLine) {
		t.Fatalf("generated daemon.yaml does not contain %q:\n%s", wantLine, rendered)
	}
	for _, dead := range []string{"gemini", "stdio"} {
		if strings.Contains(rendered, dead) {
			t.Errorf("generated daemon.yaml mentions unregistered adapter %q:\n%s", dead, rendered)
		}
	}
}
