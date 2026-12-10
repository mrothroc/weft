package cli

import (
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

func TestServingIdentityBootstrap(t *testing.T) {
	for _, source := range []string{plugin.SourceUser, plugin.SourceInstalled, plugin.SourceProject, plugin.SourceEmbedded, plugin.SourceBundled} {
		t.Run(source, func(t *testing.T) {
			dp := bootstrapTestPlugin("provider", source, plugin.BundleTool{Name: "probe", Schema: bootstrapTestSchema("value")})
			dp.Manifest.Version = "2.3"
			tools := bootstrapToolsForDiscoveredPlugin(dp)
			if len(tools) != 1 || tools[0].ServingIdentity != (plugin.ServingPluginIdentity{ID: "provider", Origin: source, Version: "2.3"}) {
				t.Fatal(tools)
			}
		})
	}
}
func TestCLIJSONOutputDocumentationContract(t *testing.T) {
	cmd := &cobra.Command{}
	RegisterOutputFlag(cmd)
	if !strings.Contains(cmd.Flags().Lookup("output").Usage, "docs/architecture/cli-json-output.md") {
		t.Fatal("missing help link")
	}
	doc, err := os.ReadFile("../../docs/architecture/cli-json-output.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"top-level object", "Arrays and scalars", "out of scope", "PLUGIN_RESULT_META_COLLISION", "jsonl", "file path"} {
		if !strings.Contains(string(doc), text) {
			t.Errorf("missing contract %q", text)
		}
	}
	agents, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(agents), "(docs/architecture/cli-json-output.md)") != 1 {
		t.Fatal("expected one orientation link")
	}
}
