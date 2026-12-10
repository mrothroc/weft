package weftlocal_test

import (
	"os"
	"strings"
	"testing"

	shareddesigns "wefthq.dev/weft/plugins/weft-local/sharedhandlers/designs"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// TestDesignSectionsDocumentedInSkillAndSupervision derives the canonical
// design-section list from its single source of truth
// (shareddesigns.CanonicalSections) and requires every section name to appear
// in both docs that teach an agent how to author a review-ready design:
// weft-local's skill.md and the shared agent-supervision topic.
//
// Deriving the list at runtime (rather than hard-coding it here) is the point:
// removing or renaming a section in the canonical source does not silently
// leave the docs teaching the old set — the doc that no longer names it fails.
func TestDesignSectionsDocumentedInSkillAndSupervision(t *testing.T) {
	sections := shareddesigns.CanonicalSections()
	if len(sections) == 0 {
		t.Fatal("shareddesigns.CanonicalSections() returned no sections; the docs guard would pass vacuously")
	}

	// skill.md is not part of the plugin's embedded bundle; it is read from the
	// plugin directory, which is this test's own package directory.
	skill, err := os.ReadFile("skill.md")
	if err != nil {
		t.Fatalf("read skill.md: %v", err)
	}

	supervision, err := sdlccontract.ReadDoc("agent-supervision")
	if err != nil {
		t.Fatalf("sdlccontract.ReadDoc(\"agent-supervision\"): %v", err)
	}

	docs := []struct {
		name string
		body []byte
	}{
		{name: "plugins/weft-local/skill.md", body: skill},
		{name: "sdlc-contract/docs/agent-supervision.md", body: supervision},
	}

	for _, doc := range docs {
		t.Run(doc.name, func(t *testing.T) {
			if len(doc.body) == 0 {
				t.Fatalf("%s is empty", doc.name)
			}
			for _, section := range sections {
				if !strings.Contains(string(doc.body), section) {
					t.Errorf("%s does not name canonical design section %q", doc.name, section)
				}
			}
		})
	}
}
