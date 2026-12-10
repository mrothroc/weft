package provenance

import "testing"

// registerTestMetadata registers provenance metadata mirroring the values
// weft-local declares in plugins/weft-local/plugin.yaml bundle.metadata
// (producer_names / review_kinds). Production hosts get the same values via
// pluginruntime.SeedProvenanceFromVocabulary at boot; the plugin subprocess
// registers them at init(). The previous registration is restored on cleanup
// so tests stay order-independent.
func registerTestMetadata(t *testing.T) {
	t.Helper()
	prev := ActiveMetadata()
	RegisterMetadata(&ProvenanceMetadata{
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
	t.Cleanup(func() { setMetadataForTest(prev) })
}

// setMetadataForTest installs meta directly, allowing nil (RegisterMetadata
// ignores nil so it cannot clear a registration).
func setMetadataForTest(meta *ProvenanceMetadata) {
	registeredMeta.Lock()
	defer registeredMeta.Unlock()
	registeredMeta.meta = meta
}

func TestNormalizeSource(t *testing.T) {
	registerTestMetadata(t)

	tests := []struct {
		name       string
		source     string
		gateName   string
		wantSource string
		wantMode   string
		wantTrust  string
		wantKind   string
	}{
		{name: "local", source: "local", wantSource: "local", wantMode: "local", wantTrust: "deterministic"},
		{name: "hybrid", source: "local+cloud", wantSource: "local+cloud", wantMode: "hybrid", wantTrust: "mixed"},
		{name: "cloud plan", source: "cloud:plan_review", wantSource: "cloud:plan_review", wantMode: "cloud", wantTrust: "remote", wantKind: "plan"},
		{name: "gate fallback", gateName: "code-review", wantSource: "code-review", wantMode: "local", wantTrust: "deterministic", wantKind: "code"},
		{name: "unknown plugin", source: "custom-provider", wantSource: "custom-provider", wantMode: "plugin", wantTrust: "unknown"},

		// plugin-registered producer names admit known local producers...
		{name: "local code_review", source: "code_review", wantSource: "code_review", wantMode: "local", wantTrust: "deterministic", wantKind: "code"},
		{name: "local code_review_async", source: "code_review_async", wantSource: "code_review_async", wantMode: "local", wantTrust: "deterministic", wantKind: "code"},
		{name: "local design_review", source: "design-review", wantSource: "design-review", wantMode: "local", wantTrust: "deterministic", wantKind: "design"},

		// ...but a cloud-originated source string that forgot the "cloud:"
		// prefix MUST NOT inherit local-mode/deterministic trust. It falls
		// through to the unknown-plugin branch instead of the loose
		// HasPrefix("code_review") that previously misclassified it.
		{name: "cloud code_review_v2 missing prefix", source: "code_review_v2", wantSource: "code_review_v2", wantMode: "plugin", wantTrust: "unknown", wantKind: "code"},
		{name: "cloud plan_review_remote missing prefix", source: "plan_review_remote", wantSource: "plan_review_remote", wantMode: "plugin", wantTrust: "unknown", wantKind: "plan"},
		{name: "cloud design_review_beta missing prefix", source: "design_review_beta", wantSource: "design_review_beta", wantMode: "plugin", wantTrust: "unknown", wantKind: "design"},

		// Cloud producers correctly using the prefix stay mode=cloud.
		{name: "cloud code_review_async with prefix", source: "cloud:code_review_async", wantSource: "cloud:code_review_async", wantMode: "cloud", wantTrust: "remote", wantKind: "code"},
		{name: "cloud design_review with prefix", source: "cloud:design_review", wantSource: "cloud:design_review", wantMode: "cloud", wantTrust: "remote", wantKind: "design"},

		// Retired host literals: code_static / code_generated_client used to
		// be rewritten to source="local" by a hardcoded host branch. Nothing
		// emits them (verified across the host and bundled plugins) and they are not in
		// the plugin's declared producer vocabulary, so they classify as
		// unknown plugin producers like any other unregistered source.
		{name: "code_static no longer host-special-cased", source: "code_static", wantSource: "code_static", wantMode: "plugin", wantTrust: "unknown", wantKind: "code"},
		{name: "code_generated_client no longer host-special-cased", source: "code_generated_client", wantSource: "code_generated_client", wantMode: "plugin", wantTrust: "unknown", wantKind: "code"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeSource(tt.source, tt.gateName)
			if got.Source != tt.wantSource {
				t.Fatalf("Source = %q, want %q", got.Source, tt.wantSource)
			}
			if got.Mode != tt.wantMode {
				t.Fatalf("Mode = %q, want %q", got.Mode, tt.wantMode)
			}
			if got.Trust != tt.wantTrust {
				t.Fatalf("Trust = %q, want %q", got.Trust, tt.wantTrust)
			}
			if tt.wantKind != "" && got.ReviewKind != tt.wantKind {
				t.Fatalf("ReviewKind = %q, want %q", got.ReviewKind, tt.wantKind)
			}
		})
	}
}

// TestNormalizeSource_NoMetadata verifies the neutral behavior of a host with
// no plugin vocabulary registered: producers are never classified as local and
// no review kind is assigned — the host carries zero domain literals of its
// own. Mode words ("local", "local+cloud") and the cloud: prefix contract are
// host-owned and keep working without metadata.
func TestNormalizeSource_NoMetadata(t *testing.T) {
	prev := ActiveMetadata()
	setMetadataForTest(nil)
	t.Cleanup(func() { setMetadataForTest(prev) })

	tests := []struct {
		name      string
		source    string
		gateName  string
		wantMode  string
		wantTrust string
		wantKind  string
	}{
		{name: "mode word local still classified", source: "local", wantMode: "local", wantTrust: "deterministic"},
		{name: "hybrid still classified", source: "local+cloud", wantMode: "hybrid", wantTrust: "mixed"},
		{name: "cloud prefix still classified", source: "cloud:plan_review", wantMode: "cloud", wantTrust: "remote", wantKind: ""},
		{name: "producer name unknown without metadata", source: "code_review", wantMode: "plugin", wantTrust: "unknown", wantKind: ""},
		{name: "gate name gets no kind without metadata", gateName: "code-review", wantMode: "plugin", wantTrust: "unknown", wantKind: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := NormalizeSource(tt.source, tt.gateName)
			if got.Mode != tt.wantMode {
				t.Fatalf("Mode = %q, want %q", got.Mode, tt.wantMode)
			}
			if got.Trust != tt.wantTrust {
				t.Fatalf("Trust = %q, want %q", got.Trust, tt.wantTrust)
			}
			if got.ReviewKind != tt.wantKind {
				t.Fatalf("ReviewKind = %q, want %q", got.ReviewKind, tt.wantKind)
			}
		})
	}
}
