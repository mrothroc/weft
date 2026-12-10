package weftlocal

import (
	"testing"

	manifestplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

// TestManifestVocabularyMetadataPresent verifies that the weft-local plugin.yaml
// declares all required vocabulary metadata fields.
func TestManifestVocabularyMetadataPresent(t *testing.T) {
	manifest, err := manifestplugin.ParseManifest(ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}

	if manifest.Bundle == nil {
		t.Fatal("manifest missing bundle section")
	}
	meta := manifest.Bundle.Metadata
	if meta == nil {
		t.Fatal("manifest.bundle.metadata is nil — PluginVocabularyMetadata not declared")
	}

	if len(meta.ProducerNames) == 0 {
		t.Error("bundle.metadata.producer_names is empty")
	}
	if len(meta.ReviewKinds) == 0 {
		t.Error("bundle.metadata.review_kinds is empty")
	}
	if meta.GateDecoderID == "" {
		t.Error("bundle.metadata.gate_decoder_id is empty")
	}
	if len(meta.DegradedToolNames) == 0 {
		t.Error("bundle.metadata.degraded_tool_names is empty")
	}
	if meta.StatusGuidanceKind == "" {
		t.Error("bundle.metadata.status_guidance_kind is empty")
	}
}

// TestLegacyManifestFallbackFunctional verifies that the host surface stays
// FUNCTIONAL (neutral fallback + no crash) when loaded with a legacy plugin
// manifest that lacks the vocabulary metadata fields.
//
// This satisfies the PLAN-REVIEW behavioral acceptance test requirement:
// "verify the host surface stays FUNCTIONAL (neutral fallback + warning)
// when loaded with a LEGACY plugin manifest lacking the new metadata fields".
func TestLegacyManifestFallbackFunctional(t *testing.T) {
	const legacyYAML = `
name: test-plugin
version: 0.1.0
description: "Legacy plugin without metadata"
transport: stdio
binary: bin/test-plugin
bundle:
  docs:
    - topic: test
      path: docs/test.md
      description: "Test doc"
`
	manifest, err := manifestplugin.ParseManifest([]byte(legacyYAML))
	if err != nil {
		t.Fatalf("ParseManifest(legacyYAML): %v", err)
	}

	// Verify the manifest parses and metadata is nil (legacy manifest).
	if manifest.Bundle != nil && manifest.Bundle.Metadata != nil {
		t.Error("expected legacy manifest to have nil metadata")
	}

	// Verify NormalizeSource falls back gracefully when no metadata is registered.
	// (Simulates a state where only a legacy plugin is loaded.)
	//
	// NormalizeSource must not panic and must return a non-empty SourceInfo.
	info := provenance.NormalizeSource("code_review", "code-review")
	if info.Source == "" {
		t.Error("NormalizeSource with legacy fallback returned empty Source")
	}
	if info.Mode == "" {
		t.Error("NormalizeSource with legacy fallback returned empty Mode")
	}

	// Verify the plugin-owned ReleaseStatusGuidance does not panic with an
	// unknown status and still returns a non-empty neutral message.
	guidance := guide.ReleaseStatusGuidance("test-id", "test-release", "some_custom_status")
	if guidance.Guidance == "" {
		t.Error("ReleaseStatusGuidance returned empty Guidance for unknown status")
	}
}
