package weftlocal_test

import (
	"testing"

	hostplugin "wefthq.dev/weft/internal/plugin"
	plugins "wefthq.dev/weft/plugins"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// TestSharedDocsSourcedFromContract is the weft-local half of the cross-repo
// docs parity guarantee. It proves weft-local sources every shared SDLC topic
// from the single shared location (the sdlc-contract module), so weft-local and
// the cloud plugin cannot drift on those topics.
//
// The cloud plugin has a mirror test that pins the cloud manifest + bodies
// to the SAME sdlccontract.DocNames()/ReadDoc/Docs values. Because both plugins
// are pinned to the identical shared set, topic-set equality between the two
// docs surfaces holds transitively — there is no cross-repo internal import
// (which the boundary forbids); the shared contract is the common referent.
func TestSharedDocsSourcedFromContract(t *testing.T) {
	manifest, err := hostplugin.ParseManifest(weftlocal.ManifestYAML)
	if err != nil {
		t.Fatalf("ParseManifest(weft-local): %v", err)
	}
	if manifest.Bundle == nil {
		t.Fatal("weft-local manifest has no bundle")
	}

	// Index the manifest's declared docs by topic.
	declared := make(map[string]hostplugin.BundleDoc, len(manifest.Bundle.Docs))
	for _, d := range manifest.Bundle.Docs {
		declared[d.Topic] = d
	}

	for _, doc := range sdlccontract.Docs() {
		t.Run(doc.Name, func(t *testing.T) {
			// (1) weft-local's manifest declares the shared SDLC topic...
			bd, ok := declared[doc.Name]
			if !ok {
				t.Fatalf("weft-local plugin.yaml bundle.docs is missing shared SDLC topic %q", doc.Name)
			}
			// (2) ...with the canonical path and the shared description.
			wantPath := "docs/" + doc.Name + ".md"
			if bd.Path != wantPath {
				t.Errorf("topic %q path = %q, want %q", doc.Name, bd.Path, wantPath)
			}
			if bd.Description != doc.Description {
				t.Errorf("topic %q description = %q, want (from sdlc-contract) %q", doc.Name, bd.Description, doc.Description)
			}
			// (3) The body the host resolves for that path (via the embedded
			// discovery overlay) is byte-identical to the shared source — i.e.
			// weft-local ships no forked copy.
			viaHost, err := plugins.ReadBuiltinFile("weft-local/" + bd.Path)
			if err != nil {
				t.Fatalf("ReadBuiltinFile(weft-local/%s): %v", bd.Path, err)
			}
			viaContract, err := sdlccontract.ReadDoc(doc.Name)
			if err != nil {
				t.Fatalf("sdlccontract.ReadDoc(%q): %v", doc.Name, err)
			}
			if len(viaHost) == 0 {
				t.Fatalf("host-resolved body for %q is empty", doc.Name)
			}
			if string(viaHost) != string(viaContract) {
				t.Fatalf("host-resolved body for %q (%d bytes) differs from sdlc-contract (%d bytes) — weft-local has forked the doc", doc.Name, len(viaHost), len(viaContract))
			}
		})
	}
}

// TestBundledTopicsSupersetOfSharedDocs asserts weft-local's advertised topic
// set includes every shared SDLC topic (and legitimately more — weft-local also
// serves local-only topics such as multi-executor, so full-set equality with
// cloud is neither required nor desirable; equality holds over the shared set).
func TestBundledTopicsSupersetOfSharedDocs(t *testing.T) {
	have := make(map[string]struct{}, len(weftlocal.BundledTopics))
	for _, tpc := range weftlocal.BundledTopics {
		have[tpc.Name] = struct{}{}
	}
	for _, name := range sdlccontract.DocNames() {
		if _, ok := have[name]; !ok {
			t.Errorf("weft-local BundledTopics is missing shared SDLC topic %q", name)
		}
	}
	if len(weftlocal.BundledTopics) <= len(sdlccontract.DocNames()) {
		t.Errorf("weft-local BundledTopics (%d) should exceed the shared SDLC set (%d) — local-only topics are expected",
			len(weftlocal.BundledTopics), len(sdlccontract.DocNames()))
	}
}
