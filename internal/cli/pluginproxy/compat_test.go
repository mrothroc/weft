package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/fixture"
)

func TestCompat_DynamicSchemaPath_LoadedAndProxied(t *testing.T) {
	var reads int
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "sample-pinger",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": &plugin.Component{Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:        "ping",
				Description: "Dynamic schema path ping fixture",
				SchemaPath:  "schemas/ping.json",
			}}},
		},
		Source: plugin.SourceUser,
		ReadFile: func(path string) ([]byte, error) {
			reads++
			if path != "schemas/ping.json" {
				t.Fatalf("ReadFile path = %q, want schemas/ping.json", path)
			}
			return os.ReadFile(pingSchemaPath())
		},
	}, fakePingTransport())

	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	root := &cobra.Command{Use: "weft"}
	if err := Register(root, app.SelectActiveBundleTools(pm)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if reads != 1 {
		t.Fatalf("ReadFile calls = %d, want 1", reads)
	}
	ping := childByName(root, "ping")
	if ping == nil {
		t.Fatal("missing ping command")
	}
	for _, action := range []string{"status", "echo"} {
		if childByName(ping, action) == nil {
			t.Fatalf("missing ping %q subcommand", action)
		}
	}
}

func TestCompat_HelpReflectsSchemaAcrossModes(t *testing.T) {
	for _, mode := range []string{"local", "basic"} {
		t.Run("mode="+mode, func(t *testing.T) {
			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{{
				Name:        "widgets",
				Description: "Widget fixture",
				Schema:      widgetEchoSchema(),
				Component:   "tools",
				Timeout:     time.Second,
				OwnerPlugin: "widget-tools",
				Transport:   &fakeTransport{},
			}}); err != nil {
				t.Fatalf("Register: %v", err)
			}

			stdout, stderr, err := executeCommand(t, root, "widgets", "echo", "--help")
			if err != nil {
				t.Fatalf("help: %v\nstderr=%s", err, stderr)
			}
			if !containsAll(stdout, "--message", "Greeting payload") {
				t.Fatalf("help missing schema material:\n%s", stdout)
			}
		})
	}

	// A precedence-resolved tool registers regardless of deployment mode (which
	// has been retired). With the fixture plugin owning its component, its
	// bundle tool is always present in the CLI proxy.
	t.Run("precedence-resolved tool registers", func(t *testing.T) {
		pm := plugin.NewPluginManager()
		pm.LoadDiscoveredWithTransport(fixture.NewDiscoveredPlugin(), &fakeTransport{})
		if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}

		root := &cobra.Command{Use: "weft"}
		if err := Register(root, app.SelectActiveBundleTools(pm)); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if childByName(root, fixture.ToolName) == nil {
			t.Fatalf("%s should be registered by precedence", fixture.ToolName)
		}
	})
}

func TestCompat_DeprecatedAliasHandling_PluginYieldsToExistingAlias(t *testing.T) {
	root := &cobra.Command{Use: "weft"}
	existing := &cobra.Command{Use: "canonical", Aliases: []string{"legacy"}}
	root.AddCommand(existing)

	legacy := testTool(actionSchema(), &fakeTransport{})
	legacy.Name = "legacy"
	fresh := testTool(actionSchema(), &fakeTransport{})
	fresh.Name = "fresh-tool"

	if err := Register(root, []app.ActiveBundleTool{legacy, fresh}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if childByName(root, "legacy") != nil {
		t.Fatal("plugin command named legacy should yield to existing alias")
	}
	if childByName(root, "canonical") != existing {
		t.Fatal("existing canonical command was replaced")
	}
	if childByName(root, "fresh-tool") == nil {
		t.Fatal("non-colliding plugin command fresh-tool was not registered")
	}
}

func TestCompat_OneOfFlatteningRoundTrip_CLIandMCP(t *testing.T) {
	original := loadPingSchema(t)
	flat := mcp.FlattenPluginSchema(original)

	root := &cobra.Command{Use: "weft"}
	bt := app.ActiveBundleTool{
		Name:        "ping",
		Description: "Ping",
		Schema:      flat,
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "sample-pinger",
		Transport:   &fakeTransport{},
	}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	ping := childByName(root, "ping")
	if ping == nil {
		t.Fatal("missing ping command")
	}
	for _, action := range oneOfActionConsts(t, original) {
		if childByName(ping, action) == nil {
			t.Fatalf("CLI missing action subcommand %q", action)
		}
	}

	def := mcp.NewPluginProxyTool("ping", "Ping", flat, &fakeTransport{}, "tools", time.Second).Definition()
	var emitted map[string]any
	if err := json.Unmarshal(def.RawInputSchema, &emitted); err != nil {
		t.Fatalf("unmarshal MCP RawInputSchema: %v\n%s", err, def.RawInputSchema)
	}
	props, ok := emitted["properties"].(map[string]any)
	if !ok {
		t.Fatalf("MCP schema properties = %T", emitted["properties"])
	}
	for _, want := range []string{"action", "message"} {
		if _, ok := props[want]; !ok {
			t.Fatalf("MCP schema missing property %q in %#v", want, props)
		}
	}

	cliEnum := sortedStringEnum(actionEnum(flat))
	mcpEnum := sortedStringEnum(enumFromProperty(t, props["action"]))
	if !reflect.DeepEqual(cliEnum, mcpEnum) {
		t.Fatalf("action enum mismatch: CLI=%v MCP=%v", cliEnum, mcpEnum)
	}
}

func TestCompat_OODAErrorShapes_AllVariants(t *testing.T) {
	cases := []struct {
		name string
		code string
		run  func(t *testing.T) (string, error)
	}{
		{
			name: "missing transport",
			code: "PROVIDER_UNAVAILABLE",
			run: func(t *testing.T) (string, error) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				err := dispatch(context.Background(), testTool(actionSchema(), nil), map[string]any{"action": "status"}, &stdout, &stderr)
				return stderr.String(), err
			},
		},
		{
			name: "schema mismatch",
			code: "INVALID_PARAMS",
			run: func(t *testing.T) (string, error) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				err := dispatch(context.Background(), testTool(actionSchema(), &fakeTransport{}), map[string]any{"bad": math.NaN()}, &stdout, &stderr)
				return stderr.String(), err
			},
		},
		{
			name: "timeout",
			code: "TIMEOUT",
			run: func(t *testing.T) (string, error) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				bt := testTool(actionSchema(), &fakeTransport{wait: true})
				bt.Timeout = time.Millisecond
				err := dispatch(context.Background(), bt, map[string]any{"action": "status"}, &stdout, &stderr)
				return stderr.String(), err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stderr, err := tc.run(t)
			if err == nil {
				t.Fatal("expected dispatch error")
			}
			got := decodeOODA(t, stderr)
			assertOODAEnvelope(t, got, tc.code)
		})
	}

	t.Run("precedence-resolved command registers", func(t *testing.T) {
		pm := plugin.NewPluginManager()
		pm.LoadDiscoveredWithTransport(widgetToolPlugin(widgetEchoSchema()), &fakeTransport{})
		if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}

		root := &cobra.Command{Use: "weft"}
		if err := Register(root, app.SelectActiveBundleTools(pm)); err != nil {
			t.Fatalf("Register: %v", err)
		}
		if childByName(root, "widgets") == nil {
			t.Fatal("widgets tool should be registered by precedence")
		}
	})
}

func widgetEchoSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action":  map[string]any{"type": "string", "enum": []any{"echo"}},
			"message": map[string]any{"type": "string", "description": "Greeting payload"},
		},
	}
}

func widgetToolPlugin(schema map[string]any) plugin.DiscoveredPlugin {
	return plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "widget-tools",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": &plugin.Component{Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:        "widgets",
				Description: "Widget fixture",
				Schema:      schema,
			}}},
		},
		Source: plugin.SourceUser,
	}
}

func oneOfActionConsts(t *testing.T, schema map[string]any) []string {
	t.Helper()
	branches, ok := schema["oneOf"].([]any)
	if !ok {
		t.Fatalf("oneOf = %T", schema["oneOf"])
	}
	var out []string
	for _, branch := range branches {
		branchMap, ok := branch.(map[string]any)
		if !ok {
			t.Fatalf("oneOf branch = %T", branch)
		}
		props, ok := branchMap["properties"].(map[string]any)
		if !ok {
			t.Fatalf("branch properties = %T", branchMap["properties"])
		}
		action, ok := props["action"].(map[string]any)
		if !ok {
			t.Fatalf("branch action = %T", props["action"])
		}
		constant, ok := action["const"].(string)
		if !ok || constant == "" {
			t.Fatalf("branch action const = %#v", action["const"])
		}
		out = append(out, constant)
	}
	return out
}

func enumFromProperty(t *testing.T, prop any) []string {
	t.Helper()
	propMap, ok := prop.(map[string]any)
	if !ok {
		t.Fatalf("action property = %T", prop)
	}
	switch vals := propMap["enum"].(type) {
	case []any:
		out := make([]string, 0, len(vals))
		for _, v := range vals {
			s, ok := v.(string)
			if !ok || s == "" {
				t.Fatalf("enum value = %#v", v)
			}
			out = append(out, s)
		}
		return out
	case []string:
		return append([]string(nil), vals...)
	default:
		t.Fatalf("action enum = %T", propMap["enum"])
		return nil
	}
}

func sortedStringEnum(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func assertOODAEnvelope(t *testing.T, got plugin.ProtocolError, wantCode string) {
	t.Helper()
	if got.Code != wantCode {
		t.Fatalf("code = %q, want %q", got.Code, wantCode)
	}
	if got.Message == "" {
		t.Fatalf("message is empty in %#v", got)
	}
	if got.Details == nil {
		t.Fatalf("details missing in %#v", got)
	}
	next, ok := got.Details["next_action"].(string)
	if !ok || next == "" {
		t.Fatalf("details.next_action = %#v", got.Details["next_action"])
	}
}
