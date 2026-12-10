package docs

import (
	"os"
	"testing"

	"wefthq.dev/weft/internal/serveddocs"
)

func TestServedDoc_MatchesCanonical(t *testing.T) {
	const canonicalPath = "../../../docs/plugins/environment-and-transport.md"

	canonicalBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical served doc %q: %v", canonicalPath, err)
	}

	served, ok := Get("plugin-environment-and-transport", "")
	if !ok {
		t.Fatal("Get did not find embedded topic plugin-environment-and-transport")
	}
	expected, err := serveddocs.Render(canonicalBytes, canonicalPath, "plugin-environment-and-transport.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(expected) != served {
		t.Errorf("served doc is out of sync (canonical length %d, served length %d): docs/plugins/environment-and-transport.md is the source of truth and internal/mcp/docs/plugin-environment-and-transport.md is the generated served copy; run `make generate`", len(canonicalBytes), len(served))
	}
}
