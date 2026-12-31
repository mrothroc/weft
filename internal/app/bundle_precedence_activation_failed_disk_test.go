package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/client"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// This exercises real discovery, transport activation and app catalog admission.
// The MCP adapter serves those actual proxies in process; the host-wire capstone
// separately covers the production server's framing and decorators.
func TestRealDiskPluginActivationFailureBlocksLowerTools(t *testing.T) {
	pm, pr, ordinary := failedDiskToolFixture(t)
	for _, later := range []bool{false, true} {
		name := "first_reconcile"
		if later {
			name = "later_reconcile"
			if err := activateByManifest(pm, pr.configSnapshot, capability.New()); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(name, func(t *testing.T) {
			owner, _ := pm.OwnerForComponent("gates")
			if (!later && owner != "") || (later && owner != "weft-local") {
				t.Fatalf("gates owner after reconciliation = %q, later=%v", owner, later)
			}
			logs := installCapturingSlog(t)
			// One publication: list/call below consume this exact catalog.
			tools := loadPluginBundles(pm, nil, nil)
			assertFailedDiskMCP(t, tools, ordinary)
			assertDiskInversionAnnouncement(t, logs.String())
			// A separate selection inspects the CLI's typed refusal metadata.
			assertFailedDiskAdmission(t, pm)
		})
	}
	t.Run("disabled_declaration_restores_lower_tool", func(t *testing.T) {
		failed, _ := pm.GetPlugin("failed-preferred")
		failed.Discovered.Manifest.Components.Get("gates").Enabled = false
		if err := activateByManifest(pm, pr.configSnapshot, capability.New()); err != nil {
			t.Fatal(err)
		}
		logs := installCapturingSlog(t)
		for _, tool := range loadPluginBundles(pm, nil, nil) {
			if tool.Definition().Name == "releases" {
				if tool.Definition().Description != ordinary.Description {
					t.Error("disabled declaration still blocks the ordinary lower tool")
				}
				if strings.Contains(logs.String(), "plugin tool precedence inversion:") {
					t.Error("disabled declaration announced an inversion")
				}
				return
			}
		}
		t.Fatal("ordinary lower tool missing after disabling the preferred component")
	})
}

func failedDiskToolFixture(t *testing.T) (*plugin.PluginManager, pluginResult, gomcp.Tool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	runtime := t.TempDir()
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", runtime)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	dir := filepath.Join(root, ".weft", "plugins", "failed-preferred")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := plugin.Manifest{
		Name: "failed-preferred", Version: "1.0.0", Transport: "stdio", Binary: buildImmediateExitPluginBinary(t),
		Components: plugin.NewComponentMap(map[string]*plugin.Component{"gates": {Enabled: true}}),
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{
			{Name: "unique_failed_probe", SchemaPath: "schemas/unique.json"},
			{Name: "releases", SchemaPath: "schemas/shared.json"},
		}},
	}
	raw, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	pr := initPlugins(t.Context(), filepath.Join(root, ".weft", "sdlc.db"), root, &config.Config{}, "", capability.New(), nil)
	cleanupPluginResult(t, pr)
	if pr.bootErr != nil {
		t.Fatal(pr.bootErr)
	}
	failed, ok := pr.pluginMgr.GetPlugin(manifest.Name)
	if !ok || failed.Discovered.Source != plugin.SourceProject || failed.State != plugin.StateFailed || failed.Transport == nil || !errors.Is(failed.Error, plugin.ErrPluginEOF) || len(failed.ActiveComps) != 0 {
		t.Fatalf("fixture did not exercise real activation failure with a retained handle: %+v", failed)
	}
	failed.Discovered.ReadFile = func(path string) ([]byte, error) {
		t.Errorf("failed declarer schema read: %s", path)
		return nil, errors.New("failed declarer must not read assets")
	}
	lower, ok := pr.pluginMgr.GetPlugin("weft-local")
	if !ok || lower.State != plugin.StateActive || lower.Discovered.Source != plugin.SourceBundled {
		t.Fatalf("real bundled survivor not active: %+v", lower)
	}
	for _, tool := range loadBundleTools(lower.Discovered.Manifest.Bundle, "weft-local", lower.Discovered.ReadFile, lower.Transport) {
		if tool.Definition().Name == "releases" {
			return pr.pluginMgr, pr, tool.Definition()
		}
	}
	t.Fatal("bundled survivor does not declare releases")
	return nil, pluginResult{}, gomcp.Tool{}
}

func assertFailedDiskMCP(t *testing.T, tools []mcp.Tool, ordinary gomcp.Tool) {
	t.Helper()
	s := server.NewMCPServer("activation-test", "1", server.WithToolCapabilities(true))
	for _, tool := range tools {
		s.AddTool(tool.Definition(), tool.Handle)
	}
	c, err := client.NewInProcessClient(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	init := gomcp.InitializeRequest{}
	init.Params.ProtocolVersion = gomcp.LATEST_PROTOCOL_VERSION
	init.Params.ClientInfo = gomcp.Implementation{Name: "activation-test", Version: "1"}
	if _, err := c.Initialize(t.Context(), init); err != nil {
		t.Fatal(err)
	}
	listed, err := c.ListTools(t.Context(), gomcp.ListToolsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, definition := range listed.Tools {
		if definition.Name == "unique_failed_probe" {
			t.Error("unique failed tool listed")
		}
		if definition.Name == "releases" {
			found = true
			assertDiskRefusalDefinition(t, definition, ordinary)
		}
	}
	if !found {
		t.Error("releases refusal definition missing")
	}
	req := gomcp.CallToolRequest{}
	req.Params.Name = "releases"
	req.Params.Arguments = map[string]any{"action": "list", "all_projects": true}
	result, err := c.CallTool(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("real releases call: %s", raw)
	if !result.IsError || !strings.Contains(string(raw), PrecedenceInversionCode) || !strings.Contains(string(raw), "failed-preferred") || !strings.Contains(string(raw), "state failed") || !strings.Contains(string(raw), "activation") || strings.Contains(string(raw), "serving_plugin") {
		t.Errorf("call must refuse before the lower handler, without a serving identity: %s", raw)
	}
	// The survivor is running and its unrelated tool still reaches its handler.
	req.Params.Name = "projects"
	req.Params.Arguments = map[string]any{"action": "list"}
	unrelated, err := c.CallTool(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if unrelated.IsError || unrelated.Meta["serving_plugin"] == nil {
		t.Errorf("unrelated lower tool must remain callable: %+v", unrelated)
	}
}

func assertDiskRefusalDefinition(t *testing.T, got, ordinary gomcp.Tool) {
	t.Helper()
	for _, part := range []string{PrecedenceInversionCode, "failed-preferred", "state failed"} {
		if !strings.Contains(got.Description, part) {
			t.Errorf("listed releases is not the refusal definition: missing %q in %q", part, got.Description)
		}
	}
	// Compare the actual serialized schemas, including RawInputSchema overrides.
	schema := func(tool gomcp.Tool) any {
		raw, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		return value["inputSchema"]
	}
	if got.Description == ordinary.Description || reflect.DeepEqual(schema(got), schema(ordinary)) {
		t.Error("listed refusal must differ from the bundled plugin's ordinary description AND schema")
	}
}

func assertDiskInversionAnnouncement(t *testing.T, logs string) {
	t.Helper()
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		message, _ := record["msg"].(string)
		if !strings.HasPrefix(message, "plugin tool precedence inversion:") {
			continue
		}
		count++
		if record["level"] != "ERROR" || record["tool"] != "releases" || record["rejected_plugin"] != "failed-preferred" || record["serving_plugin"] != "weft-local" || !strings.Contains(record["reason"].(string), "state failed") {
			t.Errorf("incorrect inversion announcement: %s", line)
		}
	}
	if count != 1 {
		t.Errorf("inversion log records = %d, want exactly 1; logs: %s", count, logs)
	}
}

func assertFailedDiskAdmission(t *testing.T, pm *plugin.PluginManager) {
	t.Helper()
	inputs, _ := admitToolCatalog(pm)
	found := false
	for _, input := range inputs {
		if input.Name != "failed-preferred" {
			continue
		}
		found = true
		if input.OwnsComponent || !input.TransportPresent || len(input.Admitted) != 0 || len(input.Rejections) != 2 {
			t.Errorf("failed declaration evidence lost: %+v", input)
		}
		for _, rejection := range input.Rejections {
			if rejection.Kind != BlockedByInactivePlugin || rejection.PluginName != input.Name || rejection.PluginPath != input.Path || rejection.SourceRank != plugin.PluginSourceRank(plugin.SourceProject) {
				t.Errorf("inactive rejection provenance: %+v", rejection)
			}
		}
	}
	if !found {
		t.Error("failed preferred declaration missing from admission inputs")
	}
	for _, route := range selectFinalBundleTools(pm, nil, nil) {
		if route.Name == "releases" && (route.Blocked == nil || route.Blocked.Kind != BlockedByInactivePlugin || route.Blocked.RejectedPlugin != "failed-preferred") {
			t.Errorf("CLI route lacks typed inactive-plugin refusal: owner=%s blocked=%+v", route.OwnerPlugin, route.Blocked)
		}
	}
}
