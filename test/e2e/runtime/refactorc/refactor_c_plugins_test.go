package refactorc

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// startProjectMCP is the shared boot for the plugin-surface arms: an isolated
// temp project whose .weft/plugins/ fixtures are written BEFORE the real MCP
// host starts (plugin discovery is a boot snapshot).
func startProjectMCP(t *testing.T, root, home string) *e2eutil.MCPSession {
	t.Helper()
	dbPath := filepath.Join(root, ".weft", "sdlc.db")
	return e2eutil.StartMCPWithBinary(t, e2eutil.HeadBinary(t, "startProjectMCP"), dbPath, root,
		e2eutil.BuildTestEnv(home, dbPath, "WEFT_PROJECT_ROOT="+root)...)
}

func writePluginFile(t *testing.T, root, name, rel, body string) {
	t.Helper()
	path := filepath.Join(root, ".weft", "plugins", name, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	mode := os.FileMode(0o600)
	if strings.HasSuffix(rel, ".sh") {
		mode = 0o700
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// toolDescription returns one tools/list entry's description and whether the
// tool is present at all. A blocked tool is served as a refusal STUB whose
// description is the BlockedTool error (internal/app/app_bundles.go), so the
// description is the observable that distinguishes a served tool from a blocked
// placeholder.
func toolDescription(t *testing.T, session *e2eutil.MCPSession, name string) (string, bool) {
	t.Helper()
	resp := session.Send("tools/list", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("tools/list error: %s", string(resp.Error))
	}
	var payload struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &payload); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	for _, tool := range payload.Tools {
		if tool.Name == name {
			return tool.Description, true
		}
	}
	return "", false
}

// projectOwnerManifest renders a project-local (rank 4) component owner that
// declares the `releases` tool. schema is the raw bundle.tools entry body.
func projectOwnerManifest(endpoint, schema string) string {
	return fmt.Sprintf(`name: rc-owner
version: 1.0.0
transport: http
endpoint: %q
components:
  gates:
    enabled: true
    handles_gate_types: [structural]
bundle:
  tools:
    - {name: releases, %s}
`, endpoint, schema)
}

func toolServer(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(server.Close)
	return server
}

// TestRefactorC_HigherRankedFailedPluginToolNotServed pins the C5 catalog
// boundary end to end through the real MCP tool surface: a project-local
// (higher-rank) component owner that declares the same tool name as the bundled
// weft-local owner, but whose OWN tool declaration cannot be admitted, must not
// let the lower-ranked weft-local implementation be served silently. The tool
// is a blocked refusal stub in tools/list, and a tools/call is refused with
// PLUGIN_TOOL_PRECEDENCE_INVERSION naming the failed plugin.
//
// Reachability note (verified by reading internal/plugin): the sibling branch
// `ownerWithoutTransportRejections` (Kind BlockedByInactivePlugin, reason
// "plugin <name> has no tool transport (state <state>)") is NOT reachable from
// a disk-discovered project plugin. Load gives every stdio plugin a
// RecoverableTransport and every http plugin an HTTP transport, and an
// activation failure inside Reconcile deletes the component from `desired` and
// rolls ownership back to the lower-ranked plugin (internal/plugin/
// manager_reconcile.go Step 4; TestReconcile_RollsBackOwnershipOnActivationFailure).
// That branch stays at its characterization tier
// (internal/app/bundle_precedence_inactive_owner_test.go). The reachable
// end-to-end trigger is an admission rejection: the higher-ranked owner's
// declared tool fails schema admission, which produces a rejection at the same
// precedence-inversion decision point.
func TestRefactorC_HigherRankedFailedPluginToolNotServed(t *testing.T) {
	t.Run("admission_rejected_higher_ranked_owner", func(t *testing.T) {
		root := t.TempDir()
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o700); err != nil {
			t.Fatal(err)
		}
		server := toolServer(t)
		// The owner's declared `releases` tool points at a missing schema, so the
		// declaration is rejected as an asset admission failure at rank 4.
		writePluginFile(t, root, "rc-owner", "plugin.yaml", projectOwnerManifest(server.URL, "schema_path: missing-schema.json"))

		session := startProjectMCP(t, root, home)

		// The tool is present as a blocked refusal stub, never the lower-ranked
		// weft-local implementation.
		desc, present := toolDescription(t, session, "releases")
		if !present {
			t.Fatalf("releases tool is absent; want a blocked refusal stub so the operator sees why it is unavailable")
		}
		if !strings.Contains(desc, "PLUGIN_TOOL_PRECEDENCE_INVERSION") || !strings.Contains(desc, "rc-owner") {
			t.Fatalf("releases tools/list entry is not the blocked refusal stub naming rc-owner:\n%s", desc)
		}
		if !strings.Contains(desc, "bundle assets") {
			t.Fatalf("blocked stub does not advise repairing the rejected bundle assets:\n%s", desc)
		}

		// A call is refused with the typed precedence inversion, naming the
		// rejected plugin and the asset remedy; the lower weft-local handler
		// (which would answer from the SDLC store) is never reached.
		result := e2eutil.ParseToolResult(t, session.CallTool("releases", map[string]any{"action": "list"}))
		if !result.IsError {
			t.Fatalf("failed higher-ranked plugin's tool was served (fallback leaked)")
		}
		text := result.Content[0].Text
		for _, want := range []string{"PLUGIN_TOOL_PRECEDENCE_INVERSION", "rc-owner", "bundle assets", "refusing fallback to serving plugin"} {
			if !strings.Contains(text, want) {
				t.Fatalf("refusal does not contain %q: %s", want, text)
			}
		}
		if strings.Contains(text, "WORKSPACE_SCOPE_REQUIRED") {
			t.Fatalf("refusal came from the lower-ranked weft-local handler: %s", text)
		}
	})

	t.Run("active_owner_serves_tool", func(t *testing.T) {
		root := t.TempDir()
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o700); err != nil {
			t.Fatal(err)
		}
		server := toolServer(t)
		// Positive control: the same higher-ranked owner with an admissible
		// declaration serves the tool itself; nothing is blocked.
		writePluginFile(t, root, "rc-owner", "plugin.yaml", projectOwnerManifest(server.URL, "schema: {type: object, properties: {action: {type: string, enum: [list]}}}"))

		session := startProjectMCP(t, root, home)

		desc, present := toolDescription(t, session, "releases")
		if !present {
			t.Fatalf("positive control: releases tool missing")
		}
		if strings.Contains(desc, "PLUGIN_TOOL_PRECEDENCE_INVERSION") {
			t.Fatalf("positive control announced an inversion:\n%s", desc)
		}
		// The tool is served by the owner, so the call is not the precedence
		// refusal (the plugin proxy may still surface its own transport result).
		resp := session.TryCallTool("releases", map[string]any{"action": "list"})
		if resp.Error != nil && strings.Contains(string(resp.Error), "PLUGIN_TOOL_PRECEDENCE_INVERSION") {
			t.Fatalf("positive control was blocked: %s", string(resp.Error))
		}
		if resp.Error == nil {
			if result := e2eutil.ParseToolResult(t, resp.Result); result.IsError && strings.Contains(result.Content[0].Text, "PLUGIN_TOOL_PRECEDENCE_INVERSION") {
				t.Fatalf("positive control was blocked: %s", result.Content[0].Text)
			}
		}
	})

	t.Run("activation_failed_owner_tool_not_listed", func(t *testing.T) {
		// Failed activation removes callable ownership, but the preferred
		// declaration still blocks lower-ranked same-name tools. Its unique
		// tool stays absent; releases is exposed only as a precedence refusal.
		root := t.TempDir()
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o700); err != nil {
			t.Fatal(err)
		}
		writePluginFile(t, root, "rc-failing", "bin/fail.sh", "#!/bin/sh\nexit 1\n")
		writePluginFile(t, root, "rc-failing", "plugin.yaml", `name: rc-failing
version: 1.0.0
transport: stdio
binary: bin/fail.sh
components:
  gates:
    enabled: true
    handles_gate_types: [structural]
bundle:
  tools:
    - {name: rc_activation_probe, schema: {type: object, properties: {action: {type: string, enum: [probe]}}}}
    - {name: releases, schema: {type: object, properties: {action: {type: string, enum: [list]}}}}
`)

		session := startProjectMCP(t, root, home)

		if desc, present := toolDescription(t, session, "rc_activation_probe"); present {
			t.Fatalf("failed-to-activate owner's tool was listed: %s", desc)
		}
		// The uniquely-named tool is not in the catalog, so a call cannot
		// dispatch to it: either a JSON-RPC error or a per-tool error result.
		resp := session.TryCallTool("rc_activation_probe", map[string]any{"action": "probe"})
		if resp.Error != nil {
			t.Logf("tools/call rc_activation_probe refused (jsonrpc error): %s", string(resp.Error))
		} else {
			result := e2eutil.ParseToolResult(t, resp.Result)
			if !result.IsError {
				t.Fatalf("failed-to-activate owner's tool was callable: %s", resp.Result)
			}
			text := "<no content>"
			if len(result.Content) > 0 {
				text = result.Content[0].Text
			}
			t.Logf("tools/call rc_activation_probe refused (isError): %s (raw=%s)", text, resp.Result)
		}

		// The shared session discards stderr before startup, so an exact
		// inversion-log count requires capture in the shared MCP harness.
		releaseDesc, releasePresent := toolDescription(t, session, "releases")
		if !releasePresent {
			t.Fatal("releases refusal definition is missing")
		}
		for _, want := range []string{"PLUGIN_TOOL_PRECEDENCE_INVERSION", "rc-failing", "state failed"} {
			if !strings.Contains(releaseDesc, want) {
				t.Fatalf("releases tools/list entry is not the activation refusal: missing %q in %s", want, releaseDesc)
			}
		}
		if strings.Contains(releaseDesc, "Manage releases and release dependencies.") {
			t.Fatalf("releases still lists weft-local's ordinary callable description: %s", releaseDesc)
		}

		relResp := session.TryCallTool("releases", map[string]any{"action": "list"})
		refusalRaw := relResp.Result
		var refusalText string
		if relResp.Error != nil {
			refusalRaw = relResp.Error
			refusalText = string(relResp.Error)
		} else {
			result := e2eutil.ParseToolResult(t, relResp.Result)
			if !result.IsError || len(result.Content) == 0 {
				t.Fatalf("releases call must return a precedence refusal: %s", relResp.Result)
			}
			refusalText = result.Content[0].Text
			for _, content := range result.Content {
				var payload map[string]json.RawMessage
				if json.Unmarshal([]byte(content.Text), &payload) == nil && payload["items"] != nil {
					t.Fatalf("releases call reached the ordinary list handler: %s", content.Text)
				}
				if strings.Contains(content.Text, "WORKSPACE_SCOPE_REQUIRED") {
					t.Fatalf("releases refusal came from the lower-ranked handler: %s", content.Text)
				}
			}
		}
		for _, want := range []string{"PLUGIN_TOOL_PRECEDENCE_INVERSION", "rc-failing", "state failed", "Fix the rejected plugin's activation", "reload the plugin or restart the MCP session"} {
			if !strings.Contains(refusalText, want) {
				t.Fatalf("releases activation refusal missing %q: %s", want, refusalText)
			}
		}
		var envelope struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		if err := json.Unmarshal(refusalRaw, &envelope); err != nil {
			t.Fatalf("decode releases refusal metadata: %v", err)
		}
		if _, served := envelope.Meta["serving_plugin"]; served {
			t.Fatalf("precedence refusal must not identify a serving plugin, including weft-local/bundled: %s", refusalRaw)
		}

		// Positive control: the same manifest with a WORKING transport lists the
		// uniquely-named tool.
		controlRoot := t.TempDir()
		controlHome := t.TempDir()
		if err := os.MkdirAll(filepath.Join(controlRoot, ".weft"), 0o700); err != nil {
			t.Fatal(err)
		}
		server := toolServer(t)
		writePluginFile(t, controlRoot, "rc-failing", "plugin.yaml", fmt.Sprintf(`name: rc-failing
version: 1.0.0
transport: http
endpoint: %q
components:
  gates:
    enabled: true
    handles_gate_types: [structural]
bundle:
  tools:
    - {name: rc_activation_probe, schema: {type: object, properties: {action: {type: string, enum: [probe]}}}}
`, server.URL))
		controlSession := startProjectMCP(t, controlRoot, controlHome)
		desc, present := toolDescription(t, controlSession, "rc_activation_probe")
		if !present {
			t.Fatalf("positive control: working owner did not list rc_activation_probe")
		}
		t.Logf("positive control tools/list rc_activation_probe: %s", desc)
	})
}

// TestRefactorC_PluginReloadCapabilityGate pins the manifest-capability-reload
// contract end to end through the real MCP host: a manifest reload that ADDS a
// capability must make a capability-gated tool visible WITHOUT an MCP restart.
//
// weft-local's vocabulary gates its `code` tool on `review:code`. A
// project-local plugin that OWNS the gates component but declares no
// review:code capability therefore hides `code`; the MCP `config
// action=reload_plugin` path re-reads that plugin's manifest, adds the
// capability to the ownership-scoped registry, and the next tools/list serves
// `code`.
func TestRefactorC_PluginReloadCapabilityGate(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o700); err != nil {
		t.Fatal(err)
	}

	server := toolServer(t)
	manifest := func(reviewCapability bool) string {
		caps := ""
		if reviewCapability {
			caps = "\n    capabilities:\n      - {name: \"review:code\", category: review, trust: local, label: \"local code review\"}"
		}
		return fmt.Sprintf(`name: rc-gates
version: 1.0.0
transport: http
endpoint: %q
components:
  gates:
    enabled: true
    handles_gate_types: [structural]%s
`, server.URL, caps)
	}
	writePluginFile(t, root, "rc-gates", "plugin.yaml", manifest(false))

	session := startProjectMCP(t, root, home)

	before, _ := toolDescription(t, session, "tasks")
	if before == "" {
		t.Fatalf("positive control: tasks tool missing before reload")
	}
	if _, present := toolDescription(t, session, "code"); present {
		t.Fatalf("capability-gated code tool was served before the capability existed")
	}

	// Add the review:code capability to the owning plugin's manifest and reload
	// it through the real MCP config surface.
	writePluginFile(t, root, "rc-gates", "plugin.yaml", manifest(true))
	reload := e2eutil.ParseToolResult(t, session.CallTool("config", map[string]any{"action": "reload_plugin", "name": "rc-gates"}))
	if reload.IsError {
		t.Fatalf("config reload_plugin refused: %s", reload.Content[0].Text)
	}

	if _, present := toolDescription(t, session, "code"); !present {
		t.Fatalf("capability-gated code tool did not become visible after reload")
	}
}
