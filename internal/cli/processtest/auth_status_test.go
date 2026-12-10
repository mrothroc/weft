package processtest

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

var localAuthStatusFields = map[string]any{
	"active_mode": "local", "sovereignty": "LOCAL", "config_scope": "user",
	"configured": false, "logged_in": false,
}

func TestAuthStatusLocalOnlyCLIAndMCP(t *testing.T) {
	cwd, mcpHome, state, db := storeFixture(t)
	if err := os.WriteFile(filepath.Join(state, "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if files := storeFiles(t, db); len(files) != 0 {
		t.Fatalf("canonical store exists before MCP status: %v", files)
	}
	cliHome := t.TempDir()
	var mcpStderr bytes.Buffer
	t.Cleanup(func() {
		if t.Failed() && mcpStderr.Len() != 0 {
			t.Logf("MCP stderr: %s", &mcpStderr)
		}
	})
	session := startStoreMCP(t, authStatusCommand(t, cwd, mcpHome, &mcpStderr, "mcp"))
	raw := session.rpc(t, "tools/call", map[string]any{
		"name": "auth", "arguments": map[string]string{"action": "status"},
	})
	if files := storeFiles(t, db); len(files) != 0 {
		t.Fatalf("MCP status materialized the canonical store: %v", files)
	}
	var result struct {
		IsError bool `json:"isError"`
		Content []struct{ Text string }
	}
	if err := json.Unmarshal(raw, &result); err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("MCP auth status: invalid tool result (%v): %s", err, raw)
	}
	var freshness struct {
		DaemonFreshness struct{ Freshness string } `json:"daemon_freshness"`
	}
	if err := json.Unmarshal([]byte(result.Content[1].Text), &freshness); err != nil || freshness.DaemonFreshness.Freshness != "disabled" {
		t.Fatalf("MCP auth status: invalid test freshness envelope (%v): %s", err, result.Content[1].Text)
	}
	reviewSource := bundledReviewSource(t)
	mcpStatus := decodeLocalStatus(t, "MCP", []byte(result.Content[0].Text))
	mcpFields := authStatusParityFields(t, "MCP", mcpHome, reviewSource, mcpStatus)
	t.Logf("MCP auth status succeeded with the canonical store absent: active_mode=%v, config_scope=%v", mcpFields["active_mode"], mcpFields["config_scope"])

	cliStatus := runLocalCLIStatus(t, cwd, cliHome)
	cliFields := authStatusParityFields(t, "CLI", cliHome, reviewSource, cliStatus)
	if !reflect.DeepEqual(cliFields, mcpFields) {
		t.Fatalf("auth fields and capability inventory differ:\nCLI: %#v\nMCP: %#v", cliFields, mcpFields)
	}
	t.Log("CLI auth status exited 0 and matched MCP auth fields and every capability row")

	diagnosed := runLocalCLIStatus(t, cwd, t.TempDir(), "--diagnose")
	if _, ok := diagnosed["diagnostics"].(map[string]any); !ok {
		t.Fatalf("auth status --diagnose did not include a diagnostics object: %#v", diagnosed)
	}
	t.Log("CLI auth status --diagnose exited 0 with diagnostics")
}

func authStatusCommand(t *testing.T, cwd, home string, stderr *bytes.Buffer, args ...string) *exec.Cmd {
	t.Helper()
	cmd := storeCommand(t, cwd, home, args...)
	cmd.Env = runtimeenv.WorkerEnv(append(cmd.Env, "WEFT_NO_KEYCHAIN=1"))
	cmd.Stderr = stderr
	return cmd
}

func runLocalCLIStatus(t *testing.T, cwd, home string, flags ...string) map[string]any {
	t.Helper()
	var stderr bytes.Buffer
	args := append([]string{"auth", "status"}, flags...)
	stdout, err := authStatusCommand(t, cwd, home, &stderr, args...).Output()
	if err != nil {
		t.Fatalf("CLI %v: %v\nstdout: %s\nstderr: %s", args, err, stdout, &stderr)
	}
	if !bytes.HasSuffix(stdout, []byte("\n")) {
		t.Fatalf("CLI %v: want newline-ended JSON, got %q", args, stdout)
	}
	return decodeLocalStatus(t, "CLI", stdout)
}

func decodeLocalStatus(t *testing.T, surface string, raw []byte) map[string]any {
	t.Helper()
	var status map[string]any
	if err := json.Unmarshal(raw, &status); err != nil {
		t.Fatalf("%s auth status: want one JSON object, got %q (%v)", surface, raw, err)
	}
	for key, want := range localAuthStatusFields {
		if got := status[key]; got != want {
			t.Fatalf("%s auth status %s = %v, want %v", surface, key, got, want)
		}
	}
	return status
}

func authStatusParityFields(t *testing.T, surface, home, reviewSource string, status map[string]any) map[string]any {
	t.Helper()
	if want := filepath.Join(home, ".weft", "config.json"); status["config_path"] != want {
		t.Fatalf("%s auth status config_path = %v, want %s", surface, status["config_path"], want)
	}
	rows, ok := status["capabilities"].([]any)
	if !ok || len(rows) == 0 {
		t.Fatalf("%s auth status lacks a capability inventory: %#v", surface, status)
	}
	capabilities := make(map[string]map[string]any, len(rows))
	for _, row := range rows {
		fields, _ := row.(map[string]any)
		name, _ := fields["name"].(string)
		if name == "" || capabilities[name] != nil {
			t.Fatalf("%s auth status has an invalid or duplicate capability: %#v", surface, row)
		}
		if source, _ := fields["source"].(string); source == "" {
			t.Fatalf("%s capability %s has no source: %#v", surface, name, row)
		}
		if trust := fields["trust"]; trust != "local" {
			t.Fatalf("%s capability %s trust = %v, want local", surface, name, trust)
		}
		capabilities[name] = fields
	}
	for name, want := range map[string]string{"storage:local": "core", "review:code": reviewSource} {
		if got := capabilities[name]["source"]; got != want {
			t.Fatalf("%s capability %s source = %v, want %s", surface, name, got, want)
		}
	}
	projection := map[string]any{"capabilities": capabilities}
	for key := range localAuthStatusFields {
		projection[key] = status[key]
	}
	return projection
}

func bundledReviewSource(t *testing.T) string {
	t.Helper()
	paths, err := fs.Glob(bundled.FS, "staged/*/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		data, err := bundled.FS.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := plugin.ParseManifest(data)
		if err != nil {
			t.Fatal(err)
		}
		if gates := manifest.Components.Get("gates"); gates != nil {
			for _, capability := range gates.Capabilities {
				if capability.Name == "review:code" {
					return manifest.Name
				}
			}
		}
	}
	t.Fatal("no bundled manifest declares review:code")
	return ""
}
