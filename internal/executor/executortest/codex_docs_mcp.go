package executortest

import (
	"encoding/json"
	"strings"
	"testing"
)

// CodexDocsOnlyMCPOverrideArgs returns the expected Codex `-c` config pairs for
// the managed docs-only MCP server, built from literals rather than from the
// production builder so a change to that builder fails the expectation instead
// of silently following it. binary is the absolute, unresolved executable path
// (what os.Executable returns after filepath.Abs), matching production; it is
// deliberately not symlink-resolved.
func CodexDocsOnlyMCPOverrideArgs(binary string) ([]string, error) {
	command, err := json.Marshal(binary)
	if err != nil {
		return nil, err
	}
	return []string{
		"-c",
		"mcp_servers.weft.command=" + string(command),
		"-c",
		`mcp_servers.weft.args=["mcp","--docs-only"]`,
	}, nil
}

// CodexDocsOnlyMCPOverride returns the expected Codex `-c` config overrides for
// the managed docs-only MCP server. binary is the resolved engine weft path. A
// nil want returns just the four override arguments. A non-nil want merges them
// immediately before the trailing "--json"; a want without a managed
// writable-roots entry is returned unchanged because an unmanaged launch carries
// no MCP override.
func CodexDocsOnlyMCPOverride(t testing.TB, binary string, want []string) []string {
	t.Helper()
	override, err := CodexDocsOnlyMCPOverrideArgs(binary)
	if err != nil {
		t.Fatal(err)
	}
	if want == nil {
		return override
	}
	managed := false
	for _, arg := range want {
		if strings.HasPrefix(arg, "sandbox_workspace_write.writable_roots=") {
			managed = true
			break
		}
	}
	if !managed {
		return want
	}
	for i, arg := range want {
		if arg == "--json" {
			out := append([]string(nil), want[:i]...)
			out = append(out, override...)
			return append(out, want[i:]...)
		}
	}
	return append(append([]string(nil), want...), override...)
}
