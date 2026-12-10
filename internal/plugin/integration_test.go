package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

func TestEndToEnd_PluginLoadAndGateEvaluation(t *testing.T) {
	// Isolate HOME so Discover doesn't pick up real user plugins.
	t.Setenv("HOME", t.TempDir())

	// Build a test plugin binary that speaks the stdio protocol.
	binary := buildGatePlugin(t)

	// Set up a fake plugins directory with a valid plugin.yaml.
	pluginsDir := t.TempDir()
	pluginDir := filepath.Join(pluginsDir, ".weft", "plugins", "test-gate")
	if err := os.MkdirAll(pluginDir, 0755); err != nil {
		t.Fatal(err)
	}

	manifest := `name: test-gate
version: 1.0.0
transport: stdio
binary: ` + binary + `
components:
  review:
    enabled: true
    config: {review_kind_by_type: {test: [fixture-kind]}}
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	// Discover plugins from the temp directory.
	discovered, err := Discover(pluginsDir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected 1 discovered plugin, got %d", len(discovered))
	}
	if discovered[0].Manifest.Name != "test-gate" {
		t.Errorf("name = %q, want %q", discovered[0].Manifest.Name, "test-gate")
	}

	// Load and activate via PluginManager.
	mgr := NewPluginManager()
	if err := mgr.Load(discovered); err != nil {
		t.Fatalf("Load: %v", err)
	}

	mp, ok := mgr.GetPlugin("test-gate")
	if !ok {
		t.Fatal("plugin test-gate not found after Load")
	}
	if mp.State != StateLoaded {
		t.Errorf("state = %q, want %q", mp.State, StateLoaded)
	}

	// Activate review component (also starts the transport).
	rt, ok := mp.Transport.(*RecoverableTransport)
	if !ok {
		t.Fatalf("transport type = %T, want *RecoverableTransport", mp.Transport)
	}
	if err := mgr.Activate("test-gate", []string{"review"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if rt.CurrentTransport() == nil {
		t.Fatal("recoverable transport did not start an underlying stdio transport")
	}

	// Send the canonical review request over the discovered provider's stdio.
	router := NewProcessGateRouter(NewComponentRouter(mgr))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	result, err := router.EvaluateGate(ctx, &process.GateRouteRequest{
		GateName: "test",
		Artifact: map[string]string{"key": "value"},
	})
	if err != nil {
		t.Fatalf("EvaluateGate: %v", err)
	}
	if !result.Passed {
		t.Fatalf("test gate did not approve: %+v", result)
	}

	// Clean shutdown.
	if err := mgr.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func buildGatePlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "gate-plugin")

	program := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}

		msgType, _ := msg["type"].(string)
		switch msgType {
		case "init":
			resp := map[string]interface{}{
				"type":             "init_response",
				"name":             "test-gate",
				"version":          "1.0.0",
				"components":       []string{"review"},
				"protocol_version": "1.0",
			}
			data, _ := json.Marshal(resp)
			fmt.Println(string(data))
		case "request":
			reqID, _ := msg["request_id"].(string)
			params, _ := msg["params"].(map[string]interface{})
			payload, _ := params["project_data"].(map[string]interface{})
			result := map[string]interface{}{
				"gate_name": params["gate_name"],
				"passed": payload["key"] == "value",
			}
			resultBytes, _ := json.Marshal(result)
			resp := map[string]interface{}{
				"type":       "response",
				"result":     json.RawMessage(resultBytes),
				"request_id": reqID,
			}
			data, _ := json.Marshal(resp)
			fmt.Println(string(data))
		case "shutdown":
			os.Exit(0)
		}
	}
}
`

	if err := os.WriteFile(src, []byte(program), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"))
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("building gate plugin: %v", err)
	}

	return bin
}
