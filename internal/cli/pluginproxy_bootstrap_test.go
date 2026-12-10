package cli

// Tests for the pre-dispatch plugin-proxy bootstrap tree.
//
// The defect these pin: bootstrapEmbeddedProxyTools built the flag surface
// that `weft <tool> <action> --help` renders from EMBEDDED plugins only, and
// stamped every tool with the embedded source rank. So --help advertised the
// lowest-precedence plugin's schema while dispatch used the authoritative
// ActiveBundleTools() selection. These tests freeze the corrected contract:
//   - a discovered plugin's OWN source rank, not a constant;
//   - the higher-precedence declarer wins a same-name tool collision
//     (selection, not union);
//   - an unreadable schema is a named WARN diagnostic, not a silent skip.

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/plugin"
)

func bootstrapTestSchema(props ...string) map[string]any {
	properties := make(map[string]any, len(props))
	for _, p := range props {
		properties[p] = map[string]any{"type": "string"}
	}
	return map[string]any{"type": "object", "properties": properties}
}

func bootstrapTestPlugin(name, source string, tools ...plugin.BundleTool) plugin.DiscoveredPlugin {
	return plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{Name: name, Bundle: &plugin.Bundle{Tools: tools}},
		Source:   source,
		ReadFile: func(string) ([]byte, error) { return nil, errors.New("unreadable") },
	}
}

// Test 1: the bootstrap must assign the SOURCE RANK OF THE DISCOVERED PLUGIN,
// not a hard-coded embedded constant. Two plugins at different tiers must
// produce different ranks that match plugin.PluginSourceRank(dp.Source).
func TestBootstrapToolSourceRankFollowsDiscoveredPlugin(t *testing.T) {
	cases := []struct {
		name   string
		source string
	}{
		{"embedded", plugin.SourceEmbedded},
		{"project", plugin.SourceProject},
	}
	ranks := map[string]int{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dp := bootstrapTestPlugin(tc.name, tc.source, plugin.BundleTool{
				Name:   tc.name + "_probe",
				Schema: bootstrapTestSchema("a"),
			})
			tools := bootstrapToolsForDiscoveredPlugin(dp)
			if len(tools) != 1 {
				t.Fatalf("bootstrapToolsForDiscoveredPlugin returned %d tools; want 1", len(tools))
			}
			want := plugin.PluginSourceRank(tc.source)
			if tools[0].SourceRank != want {
				t.Fatalf("SourceRank = %d; want %d (rank of source %q)", tools[0].SourceRank, want, tc.source)
			}
			ranks[tc.source] = tools[0].SourceRank
		})
	}
	if ranks[plugin.SourceEmbedded] == ranks[plugin.SourceProject] {
		t.Fatalf("embedded and project discovered plugins produced equal SourceRank %d; bootstrap is not reading dp.Source", ranks[plugin.SourceEmbedded])
	}
}

// Test 2: a same-name tool declared by two tiers must resolve to the
// higher-precedence declarer's schema. The low tier declares a property the
// high tier does NOT (legacy_only) so the assertion proves selection rather
// than union.
func TestBootstrapHigherPrecedenceDeclarerWinsFlagSurface(t *testing.T) {
	const toolName = "boot_probe_sel"
	low := bootstrapTestPlugin("low-tier", plugin.SourceEmbedded, plugin.BundleTool{
		Name:   toolName,
		Schema: bootstrapTestSchema("a", "legacy_only"),
	})
	high := bootstrapTestPlugin("high-tier", plugin.SourceProject, plugin.BundleTool{
		Name:   toolName,
		Schema: bootstrapTestSchema("a", "b"),
	})

	var all []app.ActiveBundleTool
	for _, dp := range []plugin.DiscoveredPlugin{low, high} {
		all = append(all, bootstrapToolsForDiscoveredPlugin(dp)...)
	}
	all = app.DedupeActiveBundleToolsByOwnerRank(all)

	root := &cobra.Command{Use: "weft"}
	if err := pluginproxy.Register(root, all); err != nil {
		t.Fatalf("Register: %v", err)
	}
	probe, _, err := root.Find([]string{toolName})
	if err != nil {
		t.Fatalf("Find %q: %v", toolName, err)
	}
	if probe.Name() != toolName {
		t.Fatalf("bootstrap tree has no %q command (dedupe dropped the winner); flags: %s", toolName, root.Flags().FlagUsages())
	}
	if probe.Flags().Lookup("b") == nil {
		t.Fatalf("higher-precedence declarer's --b missing; flags:\n%s", probe.Flags().FlagUsages())
	}
	if probe.Flags().Lookup("legacy-only") != nil {
		t.Fatalf("lower-precedence-only --legacy-only leaked into the flag surface (union instead of selection); flags:\n%s", probe.Flags().FlagUsages())
	}
}

// Test 3: an unreadable schema must emit a named WARN diagnostic carrying the
// stable code and the tool name — not a DEBUG-level silent skip.
func TestBootstrapSchemaUnreadableEmitsWarnDiagnostic(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	dp := plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{Name: "broken-plugin", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:       "broken_probe",
			SchemaPath: "tools/broken_probe.json",
		}}}},
		Source:   plugin.SourceEmbedded,
		ReadFile: func(string) ([]byte, error) { return nil, errors.New("no such file") },
	}
	if tools := bootstrapToolsForDiscoveredPlugin(dp); len(tools) != 0 {
		t.Fatalf("expected the unreadable tool to be skipped; got %d tools", len(tools))
	}

	var rec map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("unmarshal slog line %q: %v", line, err)
		}
		if m["tool"] == "broken_probe" {
			rec = m
		}
	}
	if rec == nil {
		t.Fatalf("no diagnostic record for the unreadable tool; captured %q", buf.String())
	}
	if rec["level"] != "WARN" {
		t.Fatalf("diagnostic level = %v; want WARN (DEBUG is invisible to operators)", rec["level"])
	}
	if rec["code"] != "CLI_TOOL_SCHEMA_UNREADABLE" {
		t.Fatalf("diagnostic code = %v; want CLI_TOOL_SCHEMA_UNREADABLE", rec["code"])
	}
}

func TestBootstrapUnrenderableActionSchemaSkipsTool(t *testing.T) {
	const broken = `{"type":"object","properties":{"action":{"enum":["open","close"]}},"oneOf":[
		{"properties":{"action":{"const":"open"}},"if":{}},
		{"properties":{"action":{"const":"close"}}}]}`
	raw := map[string]any{}
	if err := json.Unmarshal([]byte(broken), &raw); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "tools/unrenderable.json"} {
		t.Run("path="+path, func(t *testing.T) {
			bad := plugin.BundleTool{Name: "unrenderable_probe", SchemaPath: path}
			if path == "" {
				bad.Schema = raw
			}
			dp := bootstrapTestPlugin("render-probe", plugin.SourceProject, bad, plugin.BundleTool{
				Name: "healthy_probe", Schema: bootstrapTestSchema("message"),
			})
			dp.ReadFile = func(string) ([]byte, error) { return []byte(broken), nil }
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			root := &cobra.Command{Use: "weft"}
			defer pluginproxy.Reset(root)
			if err := pluginproxy.Register(root, bootstrapToolsForDiscoveredPlugin(dp)); err != nil {
				t.Fatal(err)
			}
			if badTool, _, _ := root.Find([]string{"unrenderable_probe"}); badTool.Name() == "unrenderable_probe" {
				t.Error("bootstrap registered an unrenderable declaration")
			}
			if goodTool, _, _ := root.Find([]string{"healthy_probe"}); goodTool.Name() != "healthy_probe" {
				t.Error("bootstrap failed to register the valid sibling")
			}
			for _, want := range []string{"failed to render tool schema description", "render-probe", "unrenderable_probe", "open", "/oneOf/0/if", "unsupported object constraint", path} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("render rejection diagnostic missing %q: %q", want, logs.String())
				}
			}
		})
	}
}

func TestBootstrapRejectsReservedOutputFormat(t *testing.T) {
	dp := bootstrapTestPlugin("owner", plugin.SourceProject,
		plugin.BundleTool{Name: "reserved", Schema: bootstrapTestSchema("output_format")},
		plugin.BundleTool{Name: "legacy", Schema: bootstrapTestSchema("output")},
	)
	got := bootstrapToolsForDiscoveredPlugin(dp)
	if len(got) != 1 || got[0].Name != "legacy" {
		t.Fatalf("expected only the tool with schema-owned --output, got %+v", got)
	}
}
