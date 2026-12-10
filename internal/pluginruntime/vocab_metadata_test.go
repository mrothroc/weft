package pluginruntime

import (
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
)

// restoreProvenanceMetadata snapshots the current registration and restores it
// on cleanup so the global registry does not leak across tests.
func restoreProvenanceMetadata(t *testing.T) {
	t.Helper()
	prev := provenance.ActiveMetadata()
	t.Cleanup(func() {
		if prev != nil {
			provenance.RegisterMetadata(prev)
			return
		}
		// RegisterMetadata ignores nil; restore an empty registration so the
		// seeded values from this test cannot bleed into later tests.
		provenance.RegisterMetadata(&provenance.ProvenanceMetadata{})
	})
}

func TestSeedProvenanceFromVocabulary_RegistersNormalizedValues(t *testing.T) {
	restoreProvenanceMetadata(t)

	SeedProvenanceFromVocabulary(&plugin.PluginVocabularyMetadata{
		ProducerNames: []string{"Code-Review", " plan_review ", "design-review-async", ""},
		ReviewKinds:   map[string]string{"Code": "code", "plan": "plan", "": "dropped", "noop": ""},
	})

	meta := provenance.ActiveMetadata()
	if meta == nil {
		t.Fatal("expected metadata to be registered")
	}

	for _, want := range []string{"code_review", "plan_review", "design_review_async"} {
		if _, ok := meta.ProducerNames[want]; !ok {
			t.Errorf("ProducerNames missing normalized entry %q (have %v)", want, meta.ProducerNames)
		}
	}
	if len(meta.ProducerNames) != 3 {
		t.Errorf("ProducerNames = %v, want exactly 3 entries (empty name dropped)", meta.ProducerNames)
	}

	if meta.ReviewKinds["code"] != "code" || meta.ReviewKinds["plan"] != "plan" {
		t.Errorf("ReviewKinds = %v, want lowercase keys code/plan", meta.ReviewKinds)
	}
	if len(meta.ReviewKinds) != 2 {
		t.Errorf("ReviewKinds = %v, want exactly 2 entries (empty key and empty kind dropped)", meta.ReviewKinds)
	}
}

func TestSeedProvenanceFromVocabulary_NilOrEmptyVocabDoesNotRegister(t *testing.T) {
	restoreProvenanceMetadata(t)

	// Establish a known registration, then verify nil/empty seeds leave it
	// untouched (legacy-manifest fallback: warn, keep whatever is active).
	sentinel := &provenance.ProvenanceMetadata{
		ProducerNames: map[string]struct{}{"sentinel_producer": {}},
	}
	provenance.RegisterMetadata(sentinel)

	SeedProvenanceFromVocabulary(nil)
	if provenance.ActiveMetadata() != sentinel {
		t.Fatal("SeedProvenanceFromVocabulary(nil) must not replace the active registration")
	}

	SeedProvenanceFromVocabulary(&plugin.PluginVocabularyMetadata{})
	if provenance.ActiveMetadata() != sentinel {
		t.Fatal("SeedProvenanceFromVocabulary(empty) must not replace the active registration")
	}
}
