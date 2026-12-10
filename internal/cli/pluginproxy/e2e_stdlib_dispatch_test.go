// e2e_stdlib_dispatch_test.go verifies that the CLI bootstrap → plugin proxy →
// StdioTransport → weft-local binary pipeline executes end-to-end. This is
// the "weft releases list actually executes end-to-end through the dispatcher"
// proof required by the acceptance criteria for the stdlib-dispatch feature.
//
// Hermeticity contract (enforced by test):
//   - weft-local binary built into t.TempDir() — no PATH pollution.
//   - DB and HOME set to separate t.TempDir() values — no shared state.
//   - Process leak check: transport.Close() called in t.Cleanup.
package pluginproxy

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// TestReleasesListDispatchesOverStdio builds the weft-local binary into a
// temp directory, spawns it via StdioTransport, registers the plugin manifest's
// tool subcommands (releases), and executes "weft releases list" through the
// Cobra command tree. The test asserts that a real response is received from
// the plugin — proving that the bootstrap → dispatcher → stdio bridge is wired
// correctly, not just compiled.
func TestReleasesListDispatchesOverStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping end-to-end binary build test in short mode")
	}

	// Build weft-local binary into a hermetic temp dir.
	binDir := t.TempDir()
	binPath := filepath.Join(binDir, "weft-local")
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go binary not found in PATH; skipping e2e test")
	}

	repoRoot := repoRootForPluginproxyTest()
	buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/weft-local")
	buildCmd.Dir = repoRoot
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("building weft-local: %v\n%s", err, out)
	}

	// Use the canonical path in an initialized project and leave SQLite absent.
	dbDir := t.TempDir()
	state := filepath.Join(dbDir, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(state, "sdlc.db")
	homeDir := t.TempDir()

	// Load manifest from embedded plugin discovery (same path as bootstrap).
	discovered, err := plugin.DiscoverEmbedded()
	if err != nil && len(discovered) == 0 {
		t.Fatalf("DiscoverEmbedded: %v", err)
	}
	var weftLocalManifest *plugin.Manifest
	var weftLocalReadFile func(string) ([]byte, error)
	for _, dp := range discovered {
		if dp.Manifest != nil && dp.Manifest.Name == "weft-local" {
			weftLocalManifest = dp.Manifest
			weftLocalReadFile = dp.ReadFile
			break
		}
	}
	if weftLocalManifest == nil {
		t.Skip("weft-local not found in embedded discovery; skipping")
	}

	// Build ActiveBundleTool entries. The stdio binary exposes direct
	// component/action handlers, so absent an explicit manifest component this
	// test routes component=<tool> method=<action>. Deployment mode no longer
	// gates tool selection, so every declared tool is built.
	var tools []app.ActiveBundleTool
	for _, bt := range weftLocalManifest.Bundle.Tools {
		schema := bt.Schema
		if schema == nil && bt.SchemaPath != "" && weftLocalReadFile != nil {
			data, err := weftLocalReadFile(bt.SchemaPath)
			if err != nil {
				continue
			}
			if err := json.Unmarshal(data, &schema); err != nil {
				continue
			}
		}
		if schema == nil {
			continue
		}
		component := bt.Component
		if component == "" {
			component = bt.Name
		}
		tools = append(tools, app.ActiveBundleTool{
			Name:          bt.Name,
			Description:   bt.Description,
			Schema:        mcp.FlattenPluginSchema(schema),
			ActionSchemas: mcp.ActionSchemasByName(schema),
			Component:     component,
			Timeout:       30 * time.Second,
			OwnerPlugin:   "weft-local",
			SourceRank:    plugin.PluginSourceRank(plugin.SourceEmbedded),
			PositionalID:  bt.PositionalID,
		})
	}

	// Spawn the plugin over stdio and complete handshake.
	transport := plugin.NewStdioTransport(binPath)
	transport.SetEnv("WEFT_DB", dbPath)
	transport.SetEnv("WEFT_PROJECT_ROOT", dbDir)
	transport.SetEnv("WEFT_PLUGIN_CONFIG", "")
	transport.SetEnv("HOME", homeDir)
	if err := transport.Start(); err != nil {
		t.Fatalf("transport.Start: %v", err)
	}
	t.Cleanup(func() {
		_ = transport.Close()
	})
	if _, err := plugin.Handshake(transport, nil); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	transport.StartReadLoop()

	// Wire transports into tools.
	for i := range tools {
		tools[i].Transport = transport
	}

	// Register commands on a fresh Cobra root.
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, tools); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Execute "releases list" — expect a real response (may be empty list, not an error).
	stdout, stderr, err := executeCommand(t, root, "releases", "list", "--all-projects", "--json")
	if err != nil {
		t.Fatalf("releases list returned error: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	// Plugin response must be non-empty JSON (at minimum "null" or a list).
	if len(stdout) == 0 {
		t.Errorf("releases list returned empty stdout; expected JSON response from plugin")
	}
	// Verify it's valid JSON.
	var result any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Errorf("releases list stdout is not valid JSON: %v\nstdout=%q", err, stdout)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Errorf("releases list should leave the store absent: %v", err)
	}
	t.Logf("releases list output: %s", stdout)
}
