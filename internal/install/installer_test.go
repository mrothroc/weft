package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// roundTrip is the canonical lifecycle exercised by every adapter test:
// Read existing -> Upsert -> Render -> Write -> Read again -> verify.
// It returns the rendered bytes and the freshly re-read Config so callers
// can assert on either form.
// mustNewMCP constructs the named client and asserts it supports the MCP
// registration capability. Used by the MCP-config adapter tests, which only
// run against MCP-capable clients (claude-code, codex, cursor).
func mustNewMCP(t *testing.T, name string) MCPRegistrationInstaller {
	t.Helper()
	ins, err := New(name)
	if err != nil {
		t.Fatalf("New(%q): %v", name, err)
	}
	mcp, ok := ins.(MCPRegistrationInstaller)
	if !ok {
		t.Fatalf("%q does not implement MCPRegistrationInstaller", name)
	}
	return mcp
}

func roundTrip(t *testing.T, ins Installer, path string, name string, srv MCPServer) ([]byte, Config) {
	t.Helper()
	cfg, err := ins.Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	cfg, err = ins.Upsert(cfg, name, srv)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	rendered, err := ins.Render(cfg)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if err := ins.Write(path, cfg); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := ins.Read(path)
	if err != nil {
		t.Fatalf("re-Read: %v", err)
	}
	return rendered, got
}

// jsonAdapterCases drives both claude-code and cursor through the same
// table — they share jsonconfig.go so coverage is identical except for the
// "type":"stdio" field, which we check separately below.
type jsonAdapterCase struct {
	name         string
	clientName   string
	includesType bool
}

func TestJSONAdapters(t *testing.T) {
	cases := []jsonAdapterCase{
		{name: "claude-code/user", clientName: "claude-code", includesType: true},
		{name: "cursor/user", clientName: "cursor", includesType: false},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			runJSONAdapterTests(t, tc)
		})
	}
}

func runJSONAdapterTests(t *testing.T, tc jsonAdapterCase) {
	t.Helper()
	srv := MCPServer{
		Command: "/usr/local/bin/weft",
		Args:    []string{"mcp"},
		Env:     map[string]string{"WEFT_DB": "/tmp/weft.db"},
	}

	t.Run("empty config writes new entry", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		ins := mustNewMCP(t, tc.clientName)
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		got := readJSONFile(t, path)
		entry := requireServerEntry(t, got, ServerName)
		if entry["command"] != srv.Command {
			t.Errorf("command: got %v want %v", entry["command"], srv.Command)
		}
		if tc.includesType {
			if entry["type"] != "stdio" {
				t.Errorf("expected type=stdio, got %v", entry["type"])
			}
		} else {
			if _, ok := entry["type"]; ok {
				t.Errorf("did not expect type field, got %v", entry["type"])
			}
		}
	})

	t.Run("existing other entry is preserved", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		seed := map[string]any{
			"mcpServers": map[string]any{
				"existing": map[string]any{
					"command": "other",
					"args":    []any{"x"},
				},
			},
			// Top-level user data we should not drop.
			"otherKey": "preserve-me",
		}
		writeJSONFile(t, path, seed)

		ins := mustNewMCP(t, tc.clientName)
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		got := readJSONFile(t, path)
		if got["otherKey"] != "preserve-me" {
			t.Errorf("dropped top-level key: %v", got)
		}
		servers := got["mcpServers"].(map[string]any)
		if _, ok := servers["existing"]; !ok {
			t.Errorf("dropped existing server: %v", servers)
		}
		if _, ok := servers[ServerName]; !ok {
			t.Errorf("did not add weft server: %v", servers)
		}
	})

	t.Run("idempotent upsert does not duplicate", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		ins := mustNewMCP(t, tc.clientName)

		// First install with old command.
		old := MCPServer{Command: "/old/weft", Args: []string{"mcp"}}
		_, _ = roundTrip(t, ins, path, ServerName, old)

		// Second install with new command.
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		got := readJSONFile(t, path)
		servers := got["mcpServers"].(map[string]any)
		if len(servers) != 1 {
			t.Errorf("expected exactly 1 server, got %d: %v", len(servers), servers)
		}
		entry := servers[ServerName].(map[string]any)
		if entry["command"] != srv.Command {
			t.Errorf("command not updated: got %v want %v", entry["command"], srv.Command)
		}
	})

	t.Run("remove deletes only target entry", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		ins := mustNewMCP(t, tc.clientName)
		// Install both an unrelated server and weft.
		_, _ = roundTrip(t, ins, path, "other-thing", MCPServer{Command: "/bin/other"})
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		cfg, err := ins.Read(path)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		cfg, err = ins.Remove(cfg, ServerName)
		if err != nil {
			t.Fatalf("Remove: %v", err)
		}
		if err := ins.Write(path, cfg); err != nil {
			t.Fatalf("Write: %v", err)
		}

		got := readJSONFile(t, path)
		servers, ok := got["mcpServers"].(map[string]any)
		if !ok {
			t.Fatalf("mcpServers missing or wrong type: %T", got["mcpServers"])
		}
		if _, ok := servers[ServerName]; ok {
			t.Errorf("weft entry still present after remove")
		}
		if _, ok := servers["other-thing"]; !ok {
			t.Errorf("unrelated entry was removed: %v", servers)
		}
	})

	t.Run("remove on missing entry is no-op", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		ins := mustNewMCP(t, tc.clientName)
		cfg, err := ins.Read(path)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		_, err = ins.Remove(cfg, ServerName)
		if err != nil {
			t.Errorf("Remove on empty config returned error: %v", err)
		}
	})

	t.Run("malformed JSON is a hard error", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatalf("seed: %v", err)
		}
		ins := mustNewMCP(t, tc.clientName)
		if _, err := ins.Read(path); err == nil {
			t.Errorf("expected parse error, got nil")
		}
	})
}

// TestClaudeCodeDetect verifies path resolution for both scopes.
func TestClaudeCodeDetect(t *testing.T) {
	ins := mustNewMCP(t, "claude-code")
	t.Run("user", func(t *testing.T) {
		path, err := ins.Detect(ScopeUser, "")
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !strings.HasSuffix(path, ".claude.json") {
			t.Errorf("expected ~/.claude.json, got %s", path)
		}
	})
	t.Run("project", func(t *testing.T) {
		path, err := ins.Detect(ScopeProject, "/tmp/myrepo")
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if path != "/tmp/myrepo/.mcp.json" {
			t.Errorf("expected project .mcp.json, got %s", path)
		}
	})
	t.Run("project requires root", func(t *testing.T) {
		_, err := ins.Detect(ScopeProject, "")
		if err == nil {
			t.Errorf("expected error for empty projectRoot")
		}
	})
}

func TestCursorDetect(t *testing.T) {
	ins := mustNewMCP(t, "cursor")
	t.Run("user", func(t *testing.T) {
		path, err := ins.Detect(ScopeUser, "")
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !strings.HasSuffix(path, filepath.Join(".cursor", "mcp.json")) {
			t.Errorf("expected ~/.cursor/mcp.json, got %s", path)
		}
	})
	t.Run("project", func(t *testing.T) {
		path, err := ins.Detect(ScopeProject, "/tmp/myrepo")
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		want := filepath.Join("/tmp/myrepo", ".cursor", "mcp.json")
		if path != want {
			t.Errorf("expected %s, got %s", want, path)
		}
	})
}

func TestCodexDetect(t *testing.T) {
	ins := mustNewMCP(t, "codex")
	t.Run("user", func(t *testing.T) {
		path, err := ins.Detect(ScopeUser, "")
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !strings.HasSuffix(path, filepath.Join(".codex", "config.toml")) {
			t.Errorf("expected ~/.codex/config.toml, got %s", path)
		}
	})
	t.Run("project unsupported", func(t *testing.T) {
		_, err := ins.Detect(ScopeProject, "/tmp/myrepo")
		if err != ErrUnsupportedScope {
			t.Errorf("expected ErrUnsupportedScope, got %v", err)
		}
	})
}

// TestCodexRoundTrip verifies the TOML adapter through the full lifecycle,
// including preservation of unrelated top-level tables and existing
// mcp_servers entries.
func TestCodexRoundTrip(t *testing.T) {
	ins := mustNewMCP(t, "codex")
	srv := MCPServer{
		Command: "/usr/local/bin/weft",
		Args:    []string{"mcp"},
		Env:     map[string]string{"WEFT_DB": "/tmp/weft.db"},
	}

	t.Run("empty file gets new entry", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		_, _ = roundTrip(t, ins, path, ServerName, srv)
		data, _ := os.ReadFile(path)
		text := string(data)
		if !strings.Contains(text, "[mcp_servers.weft]") {
			t.Errorf("expected [mcp_servers.weft] table, got:\n%s", text)
		}
		if !strings.Contains(text, srv.Command) {
			t.Errorf("expected command path in output:\n%s", text)
		}
	})

	t.Run("existing TOML is preserved", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		seed := `model = "gpt-5"
personality = "pragmatic"

[projects."/some/path"]
trust_level = "trusted"

[mcp_servers.other]
command = "/bin/other"
args = ["x"]

[mcp_servers.other.env]
FOO = "bar"
`
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatalf("seed: %v", err)
		}

		_, _ = roundTrip(t, ins, path, ServerName, srv)

		data, _ := os.ReadFile(path)
		text := string(data)
		// Top-level scalars preserved.
		if !strings.Contains(text, `model = 'gpt-5'`) && !strings.Contains(text, `model = "gpt-5"`) {
			t.Errorf("dropped model setting:\n%s", text)
		}
		// Other mcp server preserved.
		if !strings.Contains(text, "[mcp_servers.other") {
			t.Errorf("dropped existing mcp_servers.other:\n%s", text)
		}
		// New entry present.
		if !strings.Contains(text, "[mcp_servers.weft") {
			t.Errorf("missing weft entry:\n%s", text)
		}
		if !strings.Contains(text, "WEFT_DB") {
			t.Errorf("missing env var:\n%s", text)
		}
	})

	t.Run("idempotent upsert", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		old := MCPServer{Command: "/old/weft", Args: []string{"mcp"}}
		_, _ = roundTrip(t, ins, path, ServerName, old)
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		// Re-read and count entries.
		cfg, err := ins.Read(path)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		tc := cfg.(*tomlConfig)
		servers := getTOMLServersMap(tc)
		if len(servers) != 1 {
			t.Errorf("expected 1 server entry, got %d: %v", len(servers), servers)
		}
		entry := servers[ServerName].(map[string]any)
		if entry["command"] != srv.Command {
			t.Errorf("command not updated: %v", entry["command"])
		}
	})

	t.Run("remove deletes only target", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		_, _ = roundTrip(t, ins, path, "other", MCPServer{Command: "/bin/other"})
		_, _ = roundTrip(t, ins, path, ServerName, srv)

		cfg, err := ins.Read(path)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		cfg, _ = ins.Remove(cfg, ServerName)
		if err := ins.Write(path, cfg); err != nil {
			t.Fatalf("Write: %v", err)
		}
		data, _ := os.ReadFile(path)
		text := string(data)
		if strings.Contains(text, "[mcp_servers.weft") {
			t.Errorf("weft entry still present:\n%s", text)
		}
		if !strings.Contains(text, "[mcp_servers.other") {
			t.Errorf("unrelated entry removed:\n%s", text)
		}
	})

	t.Run("remove last server drops mcp_servers table", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		_, _ = roundTrip(t, ins, path, ServerName, srv)
		cfg, _ := ins.Read(path)
		cfg, _ = ins.Remove(cfg, ServerName)
		_ = ins.Write(path, cfg)

		data, _ := os.ReadFile(path)
		text := string(data)
		if strings.Contains(text, "mcp_servers") {
			t.Errorf("expected mcp_servers table to be dropped, got:\n%s", text)
		}
	})
}

func TestNewUnknownClient(t *testing.T) {
	if _, err := New("not-real"); err == nil {
		t.Errorf("expected error for unknown client")
	}
}

func TestAllReturnsAllSupported(t *testing.T) {
	got := All()
	if len(got) != len(SupportedClients) {
		t.Fatalf("All() returned %d, want %d", len(got), len(SupportedClients))
	}
	gotNames := make([]string, len(got))
	for i, ins := range got {
		gotNames[i] = ins.Name()
	}
	want := append([]string(nil), SupportedClients...)
	sort.Strings(want)
	got2 := append([]string(nil), gotNames...)
	sort.Strings(got2)
	if !reflect.DeepEqual(got2, want) {
		t.Errorf("All() names = %v, want %v", got2, want)
	}
}

// --- helpers ---

func readJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return out
}

func writeJSONFile(t *testing.T, path string, doc map[string]any) {
	t.Helper()
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func requireServerEntry(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	servers, ok := doc["mcpServers"].(map[string]any)
	if !ok {
		t.Fatalf("mcpServers missing/wrong type: %T", doc["mcpServers"])
	}
	entry, ok := servers[name].(map[string]any)
	if !ok {
		t.Fatalf("server %q missing/wrong type: %T", name, servers[name])
	}
	return entry
}
