// Integration coverage for the pluginproxy CLI and MCP surfaces.
package pluginproxy

import (
	"context"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/fixture"
	"wefthq.dev/weft/tools/lintvocab"
)

func TestIntegration_CLIAndMCPProduceEquivalentEnvelopes(t *testing.T) {
	cases := []struct {
		tool    string
		idField string
	}{
		{"tasks", "task_id"},
		{"releases", "release_id"},
		{"designs", "design_id"},
		{"projects", "project_id"},
		{"epics", "epic_id"},
		{"journeys", "journey_id"},
	}

	for _, tc := range cases {
		t.Run(tc.tool, func(t *testing.T) {
			transport := &fakeTransport{}
			bt := app.ActiveBundleTool{
				Name:         tc.tool,
				Description:  "Integration fixture",
				Schema:       entityGetListSchema(tc.idField),
				Component:    "tools",
				Timeout:      time.Second,
				OwnerPlugin:  "fixture",
				PositionalID: tc.idField,
				Transport:    transport,
			}

			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
				t.Fatalf("Register: %v", err)
			}
			stdout, stderr, err := executeCommand(t, root, tc.tool, "get", "--"+strings.ReplaceAll(tc.idField, "_", "-"), "X")
			if err != nil {
				t.Fatalf("CLI execute: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
			}
			if transport.lastReq == nil {
				t.Fatal("CLI dispatch did not send a plugin request")
			}
			cliReq := *transport.lastReq

			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "get", tc.idField: "X"}
			if _, err := mcp.NewPluginProxyTool(tc.tool, "Integration fixture", bt.Schema, transport, "tools", time.Second).Handle(context.Background(), req); err != nil {
				t.Fatalf("MCP handle: %v", err)
			}
			if transport.lastReq == nil {
				t.Fatal("MCP dispatch did not send a plugin request")
			}
			mcpReq := *transport.lastReq

			assertPluginRoute(t, &cliReq)
			assertPluginRoute(t, &mcpReq)
			cliEnvelope := decodeToolEnvelope(t, cliReq.Params)
			mcpEnvelope := decodeToolEnvelope(t, mcpReq.Params)
			if cliEnvelope.Tool != mcpEnvelope.Tool {
				t.Fatalf("tool mismatch: CLI=%q MCP=%q", cliEnvelope.Tool, mcpEnvelope.Tool)
			}
			if !reflect.DeepEqual(cliEnvelope.Arguments, mcpEnvelope.Arguments) {
				t.Fatalf("arguments mismatch:\nCLI=%#v\nMCP=%#v", cliEnvelope.Arguments, mcpEnvelope.Arguments)
			}
		})
	}
}

func TestIntegration_DisablingWeftLocalRemovesSDLCCommands(t *testing.T) {
	local := loadWeftLocalManifest(t)
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: local,
		Dir:      weftLocalPluginDir(),
		Source:   plugin.SourceEmbedded,
		ReadFile: func(path string) ([]byte, error) {
			return os.ReadFile(filepath.Join(weftLocalPluginDir(), path))
		},
	}, stubTransport{})

	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	selected := app.SelectActiveBundleTools(pm)
	expectedTools := weftLocalToolNames(t, local)
	for _, name := range expectedTools {
		if !selectionContainsTool(selected, name) {
			t.Fatalf("without disabling, selection missing %q; selected=%v", name, activeToolNames(selected))
		}
	}

	disabledSet := map[string]bool{"weft-local": true}
	filtered := selected[:0]
	for _, bt := range selected {
		if disabledSet[bt.OwnerPlugin] {
			continue
		}
		filtered = append(filtered, bt)
	}
	for _, name := range expectedTools {
		if selectionContainsTool(filtered, name) {
			t.Fatalf("disabled weft-local selection still includes %q; selected=%v", name, activeToolNames(filtered))
		}
	}

	root := &cobra.Command{Use: "weft"}
	root.AddCommand(&cobra.Command{Use: "version"})
	root.AddCommand(&cobra.Command{Use: "mcp"})
	if err := Register(root, filtered); err != nil {
		t.Fatalf("Register(emptySelection): %v", err)
	}
	for _, name := range []string{"version", "mcp"} {
		if childByName(root, name) == nil {
			t.Fatalf("static command %q was removed", name)
		}
	}
}

func TestIntegration_FixtureNonSDLCPluginAppearsOnBothSurfaces(t *testing.T) {
	schema := fixture.WidgetsSchema()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(fixture.NewDiscoveredPlugin(), &fakeTransport{})

	snap := coreplugin.NewConfigSnapshot(map[string]string{"mode": "local"}, nil)
	if _, err := pm.Reconcile(snap); err != nil {
		t.Fatalf("Reconcile(local): %v", err)
	}

	selected := app.SelectActiveBundleTools(pm)
	widgets := findActiveTool(selected, "widgets")
	if widgets == nil {
		t.Fatalf("selection missing widgets; selected=%v", activeToolNames(selected))
	}
	if widgets.OwnerPlugin != fixture.PluginName {
		t.Fatalf("widgets owner = %q, want widget-tracker", widgets.OwnerPlugin)
	}

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, selected); err != nil {
		t.Fatalf("Register: %v", err)
	}
	widgetsCmd := childByName(root, "widgets")
	if widgetsCmd == nil {
		t.Fatal("missing widgets command")
	}
	for _, action := range []string{"create", "list"} {
		if childByName(widgetsCmd, action) == nil {
			t.Fatalf("missing widgets %q subcommand", action)
		}
	}

	def := mcp.NewPluginProxyTool("widgets", "Widget tracker", schema, &fakeTransport{}, "tools", time.Second).Definition()
	if def.Name != "widgets" {
		t.Fatalf("MCP definition name = %q, want widgets", def.Name)
	}

	assertPluginproxyProductionHasNoSDLCCommands(t)
}

func TestIntegration_HelpOutputMatchesSchemaAcrossModes(t *testing.T) {
	for _, mode := range []string{"local", "basic", "cloud"} {
		t.Run("mode="+mode, func(t *testing.T) {
			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{{
				Name:        "widgets",
				Description: "Widget fixture for help test",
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
			if !containsAll(stdout, "Widget fixture for help test", "Greeting payload", "--message") {
				t.Fatalf("help missing schema material:\n%s", stdout)
			}
		})
	}
}

func TestIntegration_DeprecatedAliasDispatchRoutesToCanonical(t *testing.T) {
	t.Run("host alias preservation", func(t *testing.T) {
		root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
		hostShim := &cobra.Command{Use: "probe"}
		canonical := &cobra.Command{
			Use:     "canonical",
			Aliases: []string{"legacy"},
			RunE: func(cmd *cobra.Command, _ []string) error {
				_, err := fmt.Fprint(cmd.OutOrStdout(), "canonical fired")
				return err
			},
		}
		hostShim.AddCommand(canonical)
		root.AddCommand(hostShim)

		if err := Register(root, []app.ActiveBundleTool{testTool(actionSchema(), &fakeTransport{})}); err != nil {
			t.Fatalf("Register: %v", err)
		}
		stdout, stderr, err := executeCommand(t, root, "probe", "legacy")
		if err != nil {
			t.Fatalf("execute alias: %v\nstderr=%s", err, stderr)
		}
		if !strings.Contains(stdout, "canonical fired") {
			t.Fatalf("canonical RunE did not fire; stdout=%q", stdout)
		}
	})

	// Cover canonical `id` alongside the entity-named variants now that
	// pickPositionalIDProperty only knows about `id` by default.
	// Entity-named IDs work because the fixture sets
	// ActiveBundleTool.PositionalID via the manifest-override surface that
	// replaced the old hardcoded SDLC vocabulary list.
	type posCase struct {
		idField    string
		positional string // BundleTool.positional_id; empty exercises the canonical-id default
	}
	cases := []posCase{
		{idField: "id"}, // exercises the canonical-id default with no manifest override
		{idField: "task_id", positional: "task_id"},
		{idField: "release_id", positional: "release_id"},
		{idField: "design_id", positional: "design_id"},
		{idField: "dependency_id", positional: "dependency_id"},
		{idField: "project_id", positional: "project_id"},
		{idField: "epic_id", positional: "epic_id"},
		{idField: "journey_id", positional: "journey_id"},
	}
	for _, tc := range cases {
		t.Run("positional "+tc.idField, func(t *testing.T) {
			var captured map[string]any
			transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
				envelope := decodeToolEnvelope(t, req.Params)
				captured = envelope.Arguments
				raw, _ := json.Marshal(envelope.Arguments)
				return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
			}}
			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{{
				Name:         "entity",
				Description:  "Entity command",
				Schema:       entityGetListSchema(tc.idField),
				Component:    "tools",
				Timeout:      time.Second,
				OwnerPlugin:  "fixture",
				PositionalID: tc.positional,
				Transport:    transport,
			}}); err != nil {
				t.Fatalf("Register: %v", err)
			}
			stdout, stderr, err := executeCommand(t, root, "entity", "get", "the-id-value")
			if err != nil {
				t.Fatalf("execute positional id: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
			}
			if captured[tc.idField] != "the-id-value" {
				t.Fatalf("positional arg not bound to %s; captured=%#v", tc.idField, captured)
			}
		})
	}
}

// TestIntegration_RealPluginSchemasAcceptPositionalID loads each SDLC
// tool schema from the embedded weft-local plugin (the real JSON files
// shipped to production), registers the resulting ActiveBundleTool with
// the proxy, and proves `weft <tool> get <id>` dispatches the right
// argument to the plugin transport without requiring `--id`.
//
// The cases iterate every bundle tool the weft-local manifest declares
// (catalog-driven — no hard-coded tool list) and assert positional-id
// dispatch for each tool whose flattened top-level schema declares the
// canonical `id` property; tools without one (export, ping, …) are
// skipped in-loop. A new SDLC tool added to the manifest is covered
// automatically on the next run.
func TestIntegration_RealPluginSchemasAcceptPositionalID(t *testing.T) {
	tools := weftLocalToolNames(t, loadWeftLocalManifest(t))

	for _, toolName := range tools {
		toolName := toolName
		t.Run(toolName, func(t *testing.T) {
			rawSchema := loadWeftLocalToolSchema(t, toolName)
			schema := mcp.FlattenPluginSchema(rawSchema)
			actionSchemas := mcp.ActionSchemasByName(rawSchema)
			// This test drives `<tool> get <id>`; tools without a get
			// action (knowledge, ping, …) have no such surface.
			if actions := actionEnum(schema); len(actions) > 0 && !slices.Contains(actions, "get") {
				t.Skipf("weft-local %s schema has no get action; skipping", toolName)
			}
			// The positional target must come from the GET action's own
			// schema branch (as production registration does via
			// ActionSchemas) — the flattened union also carries sibling
			// actions' id-aliasing properties (e.g. dependency_id from
			// add_dep), which must not win for `get`. It is either a
			// literal `id` property or (post id-flag convention) the
			// entity-qualified property declaring the `id` alias.
			getView := schema
			if scoped := actionSchemas["get"]; scoped != nil {
				getView = scoped
			}
			canonicalKey := "id"
			if props := schemaProperties(getView); props != nil {
				if _, ok := props["id"]; !ok {
					aliased := propertyAliasingID(props)
					if aliased == "" {
						t.Skipf("weft-local %s get schema exposes neither top-level id nor an id-aliasing property; skipping", toolName)
					}
					canonicalKey = aliased
				}
			}

			var captured map[string]any
			transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
				envelope := decodeToolEnvelope(t, req.Params)
				captured = envelope.Arguments
				raw, _ := json.Marshal(envelope.Arguments)
				return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
			}}

			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{{
				Name:          toolName,
				Description:   toolName + " fixture",
				Schema:        schema,
				ActionSchemas: actionSchemas,
				Component:     "tools",
				Timeout:       time.Second,
				OwnerPlugin:   "weft-local",
				Transport:     transport,
			}}); err != nil {
				t.Fatalf("Register: %v", err)
			}

			stdout, stderr, err := executeCommand(t, root, toolName, "get", "real-id-value")
			if err != nil {
				t.Fatalf("execute %s get: %v\nstdout=%s\nstderr=%s", toolName, err, stdout, stderr)
			}
			if got := captured[canonicalKey]; got != "real-id-value" {
				t.Fatalf("positional arg not bound to %s; captured=%#v", canonicalKey, captured)
			}
			if action := captured["action"]; action != "get" {
				t.Fatalf("action not propagated; captured=%#v", captured)
			}
		})
	}
}

func TestIntegration_TasksSchemaActionScopedFlagRouting(t *testing.T) {
	run := func(t *testing.T, args ...string) map[string]any {
		t.Helper()
		rawSchema := loadWeftLocalToolSchema(t, "tasks")
		var captured map[string]any
		transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
			envelope := decodeToolEnvelope(t, req.Params)
			captured = envelope.Arguments
			raw, _ := json.Marshal(envelope.Arguments)
			return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
		}}
		root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
		if err := Register(root, []app.ActiveBundleTool{{
			Name:          "tasks",
			Description:   "Tasks fixture",
			Schema:        mcp.FlattenPluginSchema(rawSchema),
			ActionSchemas: mcp.ActionSchemasByName(rawSchema),
			Component:     "tools",
			Timeout:       time.Second,
			OwnerPlugin:   "weft-local",
			Transport:     transport,
		}}); err != nil {
			t.Fatalf("Register: %v", err)
		}
		stdout, stderr, err := executeCommand(t, root, args...)
		if err != nil {
			t.Fatalf("execute %v: %v\nstdout=%s\nstderr=%s", args, err, stdout, stderr)
		}
		if captured == nil {
			t.Fatalf("no request captured for %v", args)
		}
		return captured
	}

	t.Run("update nests flat update field", func(t *testing.T) {
		// --id is the CLI alias for the canonical --task-id, so it normalizes
		// onto the wire key task_id.
		captured := run(t, "tasks", "update", "--id", "T", "--release-id", "R")
		if got := captured["task_id"]; got != "T" {
			t.Fatalf("task_id = %v, want T; captured=%#v", got, captured)
		}
		if _, ok := captured["release_id"]; ok {
			t.Fatalf("release_id should not be top-level on update: %#v", captured)
		}
		updateFields, ok := captured["update_fields"].(map[string]any)
		if !ok {
			t.Fatalf("update_fields missing or wrong type: %#v", captured)
		}
		if got := updateFields["release_id"]; got != "R" {
			t.Fatalf("update_fields.release_id = %v, want R; captured=%#v", got, captured)
		}
	})

	t.Run("create keeps flat field", func(t *testing.T) {
		captured := run(t, "tasks", "create", "--project-id", "P", "--name", "T", "--release-id", "R")
		if got := captured["release_id"]; got != "R" {
			t.Fatalf("release_id = %v, want R; captured=%#v", got, captured)
		}
		if _, ok := captured["update_fields"]; ok {
			t.Fatalf("create should not emit update_fields: %#v", captured)
		}
	})

	t.Run("add_dep accepts id alias", func(t *testing.T) {
		captured := run(t, "tasks", "add_dep", "--id", "T", "--depends-on-task-id", "U")
		if got := captured["task_id"]; got != "T" {
			t.Fatalf("task_id = %v, want T; captured=%#v", got, captured)
		}
		if got := captured["depends_on_task_id"]; got != "U" {
			t.Fatalf("depends_on_task_id = %v, want U; captured=%#v", got, captured)
		}
	})

	t.Run("remove_dep accepts id alias", func(t *testing.T) {
		captured := run(t, "tasks", "remove_dep", "--id", "D")
		if got := captured["dependency_id"]; got != "D" {
			t.Fatalf("dependency_id = %v, want D; captured=%#v", got, captured)
		}
	})

	t.Run("update nests canonical name", func(t *testing.T) {
		captured := run(t, "tasks", "update", "--id", "T", "--name", "New title")
		if _, ok := captured["name"]; ok {
			t.Fatalf("name should not be top-level on the CLI update: %#v", captured)
		}
		updateFields, ok := captured["update_fields"].(map[string]any)
		if !ok {
			t.Fatalf("update_fields missing or wrong type: %#v", captured)
		}
		if got := updateFields["name"]; got != "New title" {
			t.Fatalf("update_fields.name = %v, want New title; captured=%#v", got, captured)
		}
	})

	// Regression: action-scoping must not break positional-ID binding. The
	// `claim` action's scoped schema exposes task_id (declaring
	// x-weft-cli-aliases:["id"]) so the positional resolves onto the
	// entity-qualified task_id directly. `weft tasks claim <id> --agent-id A`
	// must dispatch with the positional value bound to task_id rather than
	// failing as "unknown command <id>".
	t.Run("claim binds positional id via id-aliasing property", func(t *testing.T) {
		captured := run(t, "tasks", "claim", "TASK-1", "--agent-id", "agent-7")
		if got := captured["task_id"]; got != "TASK-1" {
			t.Fatalf("positional id not bound on claim; captured=%#v", captured)
		}
		if got := captured["agent_id"]; got != "agent-7" {
			t.Fatalf("agent_id = %v, want agent-7; captured=%#v", got, captured)
		}
		if got := captured["action"]; got != "claim" {
			t.Fatalf("action = %v, want claim; captured=%#v", got, captured)
		}
	})

	// Coverage requirement: every key the generated schema advertises
	// inside the `update` action's update_fields object must map from its
	// flat CLI flag into the nested mask — not silently dropped (the old
	// "update_fields is required" footgun) and never left top-level. The
	// expected key set
	// is read from the schema itself (which gentaskschema derives from
	// tools.SupportedUpdateFields), so a new field added to the source is
	// exercised here automatically without re-importing the plugin's
	// domain package into core.
	t.Run("every update_fields key nests from its flat flag", func(t *testing.T) {
		keys := updateFieldsSchemaKeys(t)
		if len(keys) == 0 {
			t.Fatal("update action schema exposes no update_fields keys")
		}
		for key, kind := range keys {
			key, kind := key, kind
			t.Run(key, func(t *testing.T) {
				flag := "--" + plugin.ToolCLIFlagName(key)
				var want any
				var args []string
				switch kind {
				case "boolean":
					want = true
					args = []string{"tasks", "update", "--id", "T", flag}
				case "integer", "number":
					want = float64(3)
					args = []string{"tasks", "update", "--id", "T", flag, "3"}
				default:
					want = "v-" + key
					args = []string{"tasks", "update", "--id", "T", flag, want.(string)}
				}
				captured := run(t, args...)
				if _, ok := captured[key]; ok {
					t.Fatalf("%s should not be top-level on update: %#v", key, captured)
				}
				updateFields, ok := captured["update_fields"].(map[string]any)
				if !ok {
					t.Fatalf("update_fields missing or wrong type for %s: %#v", key, captured)
				}
				if got := updateFields[key]; got != want {
					t.Fatalf("update_fields.%s = %#v, want %#v; captured=%#v", key, got, want, captured)
				}
			})
		}
	})
}

// updateFieldsSchemaKeys returns the property name->JSON type map of the
// `update` action's update_fields object, read from the live weft-local
// tasks schema. This is the generated projection of
// tools.SupportedUpdateFields, so it stays in lockstep without core
// importing the plugin domain package.
func updateFieldsSchemaKeys(t *testing.T) map[string]string {
	t.Helper()
	schema := loadWeftLocalToolSchema(t, "tasks")
	oneOf, ok := schema["oneOf"].([]any)
	if !ok {
		t.Fatal("tasks schema has no oneOf array")
	}
	for _, raw := range oneOf {
		entry, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		props, ok := entry["properties"].(map[string]any)
		if !ok {
			continue
		}
		action, _ := props["action"].(map[string]any)
		if action["const"] != "update" {
			continue
		}
		uf, ok := props["update_fields"].(map[string]any)
		if !ok {
			t.Fatal("update action has no update_fields object")
		}
		ufProps, ok := uf["properties"].(map[string]any)
		if !ok {
			t.Fatal("update_fields has no properties")
		}
		out := make(map[string]string, len(ufProps))
		for name, def := range ufProps {
			d, _ := def.(map[string]any)
			kind, _ := d["type"].(string)
			out[name] = kind
		}
		return out
	}
	t.Fatal("no update action found in tasks schema")
	return nil
}

func loadWeftLocalToolSchema(t *testing.T, toolName string) map[string]any {
	t.Helper()
	path := filepath.Join(weftLocalPluginDir(), "schemas", toolName+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s schema: %v", toolName, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse %s schema: %v", toolName, err)
	}
	return schema
}

// TestIntegration_PrecedenceRegistersAllOwnedTools verifies that the CLI
// command tree registers a bundle tool from every component-owning plugin.
// Deployment mode no longer gates registration (it was retired): both plugins
// own distinct components, so both tools register.
func TestIntegration_PrecedenceRegistersAllOwnedTools(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: ownedToolManifest("alpha", "patterns", "alpha-tool"),
		Source:   plugin.SourceEmbedded,
	}, stubTransport{})
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: ownedToolManifest("beta", "meta", "beta-tool"),
		Source:   plugin.SourceUser,
	}, stubTransport{})

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if err := Register(root, app.SelectActiveBundleTools(pm)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if childByName(root, "alpha-tool") == nil {
		t.Fatal("missing alpha-tool")
	}
	if childByName(root, "beta-tool") == nil {
		t.Fatal("missing beta-tool")
	}
}

type stubTransport struct{}

func (stubTransport) Send(context.Context, *plugin.Request) (*plugin.Response, error) {
	return nil, nil
}

func (stubTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (stubTransport) Close() error { return nil }

type pluginToolEnvelope struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments"`
}

func decodeToolEnvelope(t *testing.T, raw []byte) pluginToolEnvelope {
	t.Helper()
	var envelope pluginToolEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("unmarshal tool envelope: %v\n%s", err, raw)
	}
	return envelope
}

func assertPluginRoute(t *testing.T, req *plugin.Request) {
	t.Helper()
	if req.Component != "tools" || req.Method != "handle" {
		t.Fatalf("route = %s/%s, want tools/handle", req.Component, req.Method)
	}
}

func entityGetListSchema(idField string) map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action", idField},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"get", "list"}},
			idField:  map[string]any{"type": "string", "description": "Entity ID"},
		},
	}
}

func statusOnlySchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"status"}},
		},
	}
}

func ownedToolManifest(name, component, toolName string) *plugin.Manifest {
	components := plugin.ComponentMap{}
	switch component {
	case "patterns":
		components.Set("patterns", &plugin.Component{Enabled: true})
	case "meta":
		components.Set("meta", &plugin.Component{Enabled: true})
	default:
		panic("unsupported component: " + component)
	}
	return &plugin.Manifest{
		Name:       name,
		Version:    "0.1.0",
		Transport:  "stdio",
		Binary:     "fake",
		Components: components,
		Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
			Name:        toolName,
			Description: toolName,
			Schema:      statusOnlySchema(),
		}}},
	}
}

func loadWeftLocalManifest(t *testing.T) *plugin.Manifest {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(weftLocalPluginDir(), "plugin.yaml"))
	if err != nil {
		t.Fatalf("read weft-local manifest: %v", err)
	}
	manifest, err := plugin.ParseManifest(data)
	if err != nil {
		t.Fatalf("parse weft-local manifest: %v", err)
	}
	return manifest
}

// weftLocalPluginDir returns the absolute path to the embedded weft-local
// plugin directory. It walks up from the current working directory looking
// for the go.mod that declares `module wefthq.dev/weft`, then joins
// `plugins/weft-local` from that root. This mirrors the pattern in
// internal/app/plugin_precedence_composition_test.go so the test passes
// from both the repo root and from this package's own CWD. The previous
// hardcoded "../../../" relative path silently broke when go test was
// invoked with -C or via test runners that change working directory.
func weftLocalPluginDir() string {
	return filepath.Join(repoRootForPluginproxyTest(), "plugins", "weft-local")
}

// repoRootForPluginproxyTest walks parent directories looking for the
// go.mod that declares the weft module. Panics if not found; tests should
// never run outside a weft checkout.
func repoRootForPluginproxyTest() string {
	cwd, err := os.Getwd()
	if err != nil {
		panic("repoRootForPluginproxyTest: getwd: " + err.Error())
	}
	dir := cwd
	for {
		modPath := filepath.Join(dir, "go.mod")
		if data, err := os.ReadFile(modPath); err == nil {
			// First non-empty line is `module <path>`. Compare without
			// requiring an exact byte-prefix match so trailing-comment
			// or whitespace variants do not trip us up.
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "module ") {
					if strings.TrimSpace(strings.TrimPrefix(line, "module ")) == "wefthq.dev/weft" {
						return dir
					}
					break
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			panic("repoRootForPluginproxyTest: could not find weft repo root from " + cwd)
		}
		dir = parent
	}
}

// weftLocalToolNames derives the expected tool set from the weft-local
// manifest's bundle.tools catalog. Catalog-driven on purpose: a new tool added
// to the manifest is covered automatically, and no hard-coded local copy of the
// tool list can drift (R3 D6). Deployment mode no longer filters the catalog.
func weftLocalToolNames(t *testing.T, manifest *plugin.Manifest) []string {
	t.Helper()
	if manifest == nil || manifest.Bundle == nil || len(manifest.Bundle.Tools) == 0 {
		t.Fatal("weft-local manifest declares no bundle tools — catalog derivation broken")
	}
	var names []string
	for _, bt := range manifest.Bundle.Tools {
		names = append(names, bt.Name)
	}
	return names
}

func activeToolNames(tools []app.ActiveBundleTool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func selectionContainsTool(tools []app.ActiveBundleTool, name string) bool {
	return findActiveTool(tools, name) != nil
}

func findActiveTool(tools []app.ActiveBundleTool, name string) *app.ActiveBundleTool {
	for i := range tools {
		if tools[i].Name == name {
			return &tools[i]
		}
	}
	return nil
}

func assertPluginproxyProductionHasNoSDLCCommands(t *testing.T) {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	dir := filepath.Dir(file)
	// Vocabulary lives in tools/lintvocab so adding a new SDLC entity
	// updates every purity scanner from a single edit.
	sdlcTypeRegex := lintvocab.SDLCToolTypeRegex()
	sdlcCmdRegex := lintvocab.SDLCCmdVariableRegex()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}

	var violations []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		data = maskGoComments(t, path, data)
		if loc := sdlcTypeRegex.FindIndex(data); loc != nil {
			violations = append(violations, fmt.Sprintf("%s contains SDLC type reference %q", entry.Name(), data[loc[0]:loc[1]]))
		}
		if loc := sdlcCmdRegex.FindIndex(data); loc != nil {
			violations = append(violations, fmt.Sprintf("%s contains SDLC command reference %q", entry.Name(), data[loc[0]:loc[1]]))
		}
	}

	if len(violations) > 0 {
		t.Fatalf("pluginproxy production code must stay generic. Violations:\n  %s", strings.Join(violations, "\n  "))
	}
}

func maskGoComments(t *testing.T, path string, data []byte) []byte {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, data, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	masked := append([]byte(nil), data...)
	for _, group := range file.Comments {
		for _, comment := range group.List {
			start := fset.PositionFor(comment.Pos(), false).Offset
			end := fset.PositionFor(comment.End(), false).Offset
			for i := start; i < end && i < len(masked); i++ {
				if masked[i] != '\n' {
					masked[i] = ' '
				}
			}
		}
	}
	return masked
}

func TestIntegration_ReleaseAdditionApprovalRoutesAndRenders(t *testing.T) {
	schema := loadWeftLocalToolSchema(t, "tasks")
	for _, kind := range []string{"required", "incomplete"} {
		t.Run(kind, func(t *testing.T) {
			message := "release R is in progress. Supply release_addition_approved_by and release_addition_reason for this task addition using --release-addition-approved-by and --release-addition-reason on the CLI"
			args := []string{"tasks", "update", "--task-id", "T", "--release-id", "R"}
			action := map[string]any{"action": "update", "task_id": "T", "update_fields": map[string]any{"release_id": "R"}}
			if kind == "incomplete" {
				message = "release_addition_approved_by and release_addition_reason are both required together as nonblank values for one release addition"
				args = append(args, "--release-addition-approved-by", "operator")
				action["release_addition_approved_by"] = "operator"
			}
			code := "INVALID_PARAMS"
			errorKind := "release_addition_approval_" + kind
			transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
				got := decodeToolEnvelope(t, req.Params)
				if !reflect.DeepEqual(got.Arguments, action) {
					t.Fatalf("approval routing = %#v, want %#v", got.Arguments, action)
				}
				return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Error: &plugin.ProtocolError{
					Code: code, Message: message, Details: map[string]any{"error_kind": errorKind},
				}}, nil
			}}
			tool := app.ActiveBundleTool{
				Name: "tasks", Description: "Tasks fixture", Schema: mcp.FlattenPluginSchema(schema),
				ActionSchemas: mcp.ActionSchemasByName(schema), Component: "tools",
				Timeout: time.Second, OwnerPlugin: "weft-local", Transport: transport,
			}
			root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
			if err := Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatal(err)
			}
			stdout, stderr, err := executeCommand(t, root, args...)
			var cli plugin.ProtocolError
			if decodeErr := json.Unmarshal([]byte(stderr), &cli); decodeErr != nil || err == nil || stdout != "" ||
				cli.Code != code || cli.Message != message || cli.Details["error_kind"] != errorKind {
				t.Fatalf("CLI approval refusal: stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}
			var req gomcp.CallToolRequest
			req.Params.Arguments = action
			res, err := mcp.NewPluginProxyTool(tool.Name, tool.Description, tool.Schema, transport, tool.Component, tool.Timeout).Handle(t.Context(), req)
			if err != nil || res == nil || !res.IsError || len(res.Content) != 1 {
				t.Fatalf("MCP approval refusal: %+v, %v", res, err)
			}
			content, ok := res.Content[0].(gomcp.TextContent)
			var envelope plugin.ProtocolError
			if !ok || json.Unmarshal([]byte(content.Text), &envelope) != nil ||
				envelope.Code != code || envelope.Message != message || envelope.Details["error_kind"] != errorKind {
				t.Fatalf("MCP approval envelope = %+v", res.Content)
			}
		})
	}
}
