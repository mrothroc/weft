package mcp

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

// TestMain seeds the capability gating manifest with a realistic weft-local
// vocabulary before any test in the internal/mcp package runs. This prevents
// tests that call CapabilityGatingManifest() or FilteredDefinitionByCapabilities()
// from hitting the lazy-init (core-only) fallback and getting unexpected results.
//
// weftLocalTestVocab() is defined in gating_manifest_test.go and mirrors the
// production weft-local plugin.yaml action_capabilities.
func TestMain(m *testing.M) {
	// These fixtures boot a development host with no stampable provenance.
	// They no longer exercise the guard; guard tests explicitly clear and assert this opt-out.
	if err := os.Setenv(EnvDisableStalenessCheck, "1"); err != nil {
		panic(err)
	}
	// Seed the manifest with the production weft-local vocabulary.
	// This mirrors what the real server does via InitCapabilityGatingManifest
	// in runMCPServer / RunDegraded.
	InitCapabilityGatingManifest(weftLocalTestVocab())
	// Seed provenance classification metadata with the values weft-local
	// declares in plugin.yaml bundle.metadata (producer_names/review_kinds).
	// This mirrors the production host boot, which seeds via
	// pluginruntime.SeedProvenanceFromVocabulary in app.NewWithContext.
	// (Registered directly because internal/pluginruntime imports this
	// package — using it here would create an import cycle.)
	provenance.RegisterMetadata(&provenance.ProvenanceMetadata{
		ProducerNames: map[string]struct{}{
			"code_review":         {},
			"code_review_async":   {},
			"plan_review":         {},
			"plan_review_async":   {},
			"design_review":       {},
			"design_review_async": {},
		},
		ReviewKinds: map[string]string{
			"code":    "code",
			"design":  "design",
			"plan":    "plan",
			"release": "release",
		},
	})
	os.Exit(runtimeenv.Run(m.Run))
}
