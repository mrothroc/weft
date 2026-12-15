package app

import (
	"path"
	"testing"
	"time"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
)

// TestCodeToolTimeoutIsFifteenMinutes admits the real staged weft-local bundle
// and asserts the declared code-tool timeout survives admission at 15m. It also
// guards the shared default: the host fallback must stay 30s so a future
// manifest omission cannot silently inherit this tool's longer budget.
func TestCodeToolTimeoutIsFifteenMinutes(t *testing.T) {
	if mcp.DefaultToolTimeout != 30*time.Second {
		t.Fatalf("mcp.DefaultToolTimeout = %v, want 30s", mcp.DefaultToolTimeout)
	}

	data, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("read staged weft-local manifest: %v", err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest(staged weft-local): %v", err)
	}
	if manifest.Bundle == nil {
		t.Fatal("staged weft-local manifest has no bundle")
	}

	readFile := func(name string) ([]byte, error) {
		return bundled.FS.ReadFile(path.Join("staged/weft-local", name))
	}
	tools := selectBundleTools(manifest.Bundle, manifest.Name, plugin.PluginSourceRank(plugin.SourceBundled), readFile, stubTransport{})

	var code *ActiveBundleTool
	for i := range tools {
		if tools[i].Name == "code" {
			code = &tools[i]
			break
		}
	}
	if code == nil {
		t.Fatal("code tool was not admitted from the bundled weft-local manifest")
	}
	if code.Timeout != 15*time.Minute {
		t.Fatalf("code tool timeout = %v, want 15m", code.Timeout)
	}
}
