package pluginproxy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

func TestSkeleton_PingStatusViaCLI(t *testing.T) {
	root := pingRoot(t, fakePingTransport())
	stdout, stderr, err := executeCommand(t, root, "ping", "status")
	if err != nil {
		t.Fatalf("execute: %v\nstderr=%s", err, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("unmarshal stdout: %v\n%s", err, stdout)
	}
	if got["status"] != "ok" || got["plugin"] != "weft-local" {
		t.Fatalf("stdout = %#v", got)
	}
}

func TestSkeleton_PingEchoViaCLI(t *testing.T) {
	root := pingRoot(t, fakePingTransport())
	stdout, stderr, err := executeCommand(t, root, "ping", "echo", "--message", "hello")
	if err != nil {
		t.Fatalf("execute: %v\nstderr=%s", err, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("unmarshal stdout: %v\n%s", err, stdout)
	}
	if got["echoed"] != "hello" {
		t.Fatalf("stdout = %#v", got)
	}
}

// TestSkeleton_PingRegistersByPrecedence verifies that a component-owning
// plugin's bundle tool registers in the CLI proxy. Deployment mode no longer
// gates registration (it was retired), so ping is always present when its
// plugin owns a component.
func TestSkeleton_PingRegistersByPrecedence(t *testing.T) {
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name: "weft-local",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"patterns": &plugin.Component{Enabled: true},
			}),
			Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{
				Name:        "ping",
				Description: "Walking-skeleton pilot for generic plugin command proxy",
				SchemaPath:  "schemas/ping.json",
			}}},
		},
		Source: plugin.SourceUser,
		ReadFile: func(path string) ([]byte, error) {
			if path != "schemas/ping.json" {
				t.Fatalf("unexpected schema path %q", path)
			}
			return os.ReadFile(pingSchemaPath())
		},
	}, fakePingTransport())
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	root := &cobra.Command{Use: "weft"}
	if err := Register(root, app.SelectActiveBundleTools(pm)); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if childByName(root, "ping") == nil {
		t.Fatal("ping should be registered by precedence")
	}
}

func TestSkeleton_PingHelpFromSchema(t *testing.T) {
	root := pingRoot(t, fakePingTransport())
	stdout, stderr, err := executeCommand(t, root, "ping", "echo", "--help")
	if err != nil {
		t.Fatalf("help: %v\nstderr=%s", err, stderr)
	}
	if !containsAll(stdout, "--message", "Message to echo") {
		t.Fatalf("help missing schema material:\n%s", stdout)
	}
}

func TestSkeleton_OneOfFlattening(t *testing.T) {
	flat := mcp.FlattenPluginSchema(loadPingSchema(t))
	props, ok := flat["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties = %T", flat["properties"])
	}
	if _, ok := props["message"]; !ok {
		t.Fatalf("flattened ping schema missing message: %#v", props)
	}
	if _, ok := flat["oneOf"]; ok {
		t.Fatalf("flattened ping schema should not expose oneOf: %#v", flat)
	}
}

func pingRoot(t *testing.T, transport plugin.Transport) *cobra.Command {
	t.Helper()
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	err := Register(root, []app.ActiveBundleTool{{
		Name:        "ping",
		Description: "Walking-skeleton pilot for generic plugin command proxy",
		Schema:      mcp.FlattenPluginSchema(loadPingSchema(t)),
		Component:   "tools",
		OwnerPlugin: "weft-local",
		Transport:   transport,
	}})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	return root
}

func fakePingTransport() *fakeTransport {
	return &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
		var envelope struct {
			Tool      string         `json:"tool"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &envelope); err != nil {
			return nil, err
		}
		var result json.RawMessage
		switch envelope.Arguments["action"] {
		case "status":
			result = json.RawMessage(`{"status":"ok","plugin":"weft-local","version":"0.1.0"}`)
		case "echo":
			raw, _ := json.Marshal(map[string]any{"echoed": envelope.Arguments["message"]})
			result = raw
		default:
			return nil, &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "unexpected action"}
		}
		return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
	}}
}

func loadPingSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile(pingSchemaPath())
	if err != nil {
		t.Fatalf("read ping schema: %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("unmarshal ping schema: %v", err)
	}
	return schema
}

func pingSchemaPath() string {
	return filepath.Join("..", "..", "..", "plugins", "weft-local", "schemas", "ping.json")
}

func containsAll(s string, needles ...string) bool {
	for _, needle := range needles {
		if !strings.Contains(s, needle) {
			return false
		}
	}
	return true
}
