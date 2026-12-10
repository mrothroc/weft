package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestMCP_AuthStatus_NotLoggedIn(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "mcp-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	raw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, raw)

	if status["logged_in"] != false {
		t.Errorf("expected logged_in=false, got: %v", status["logged_in"])
	}
}

func TestMCP_CloudModeNoSession_PointsToAuthLogin(t *testing.T) {
	tmpDir := t.TempDir()
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	configJSON := `{"mode":"cloud","auth.api_url":"https://api.example.invalid"}`
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(configJSON), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	// Remote storage is isolated by the fixture, not by WEFT_DB.
	e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)

	s := e2eutil.StartMCPWithEnv(t, "", tmpDir,
		"WEFT_API_URL=https://api.example.invalid",
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
	)

	resp := s.TryCallTool("auth", map[string]any{"action": "refresh"})
	if resp.Error != nil {
		t.Fatalf("expected tool result, got JSON-RPC error: %s", string(resp.Error))
	}

	var result e2eutil.ToolResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal auth refresh result: %v", err)
	}
	if !result.IsError {
		t.Fatalf("expected auth refresh to require auth")
	}
	if len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "auth action=login") {
		t.Fatalf("expected auth login guidance, got: %+v", result.Content)
	}
}

// TestMCP_CloudMode_NoCloudPlugin_BootsCleanly pins the precedence-only
// contract end to end: with "cloud" configured but no cloud storage plugin
// installed, the host resolves storage to the bundled weft-local by source
// precedence and boots CLEANLY. The former cloud-mode-requires-an-explicit-
// storage-plugin guard (and its `weft auth set-mode local` recovery) was
// retired with the mode concept — there is no longer a loud degraded-startup
// failure in this configuration.
//
// The proof is that the MCP server initializes and a core tool (auth status)
// returns a normal result rather than the retired storage/recovery diagnostic.
// (weft-local's SDLC bundle tools are activate_when-gated to local/basic mode,
// so they are intentionally absent in cloud mode — that bundle-tool mode-gating
// is a separate concern from component ownership and is covered by the later
// out-of-box cloud-boot e2e work.)
func TestMCP_CloudMode_NoCloudPlugin_BootsCleanly(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "mcp-test.db")
	e2eutil.WriteConfigMode(t, tmpDir, "cloud")

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	resp := s.TryCallTool("auth", map[string]any{"action": "status"})
	if resp.Error != nil {
		t.Fatalf("MCP server did not boot cleanly in cloud mode without a cloud plugin; got JSON-RPC error: %s", string(resp.Error))
	}

	var result e2eutil.ToolResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal auth status result: %v", err)
	}
	if result.IsError {
		text := ""
		if len(result.Content) > 0 {
			text = result.Content[0].Text
		}
		// The retired guard surfaced exactly these strings; their absence
		// proves the bundled-storage fallback replaced the loud failure.
		for _, retired := range []string{`weft auth set-mode local`, `weft plugin install example-cloud`} {
			if strings.Contains(text, retired) {
				t.Fatalf("boot still emits the retired cloud-mode storage diagnostic %q: %q", retired, text)
			}
		}
		t.Fatalf("expected clean boot via bundled storage fallback, got error: %q", text)
	}
}

func TestMCP_InvalidConfig_ReturnsStructuredDiagnostic(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "mcp-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	resp := s.TryCallTool("projects", map[string]any{"action": "list"})
	if resp.Error != nil {
		t.Fatalf("expected tool error result, got JSON-RPC error: %s", string(resp.Error))
	}

	var result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal projects diagnostic: %v", err)
	}

	var diag struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		ConfigPath string `json:"config_path"`
		Issues     []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
		} `json:"issues"`
	}
	if len(result.Content) == 0 {
		t.Fatal("expected text content in degraded response")
	}
	diagText := result.Content[0].Text
	if err := json.Unmarshal([]byte(diagText), &diag); err != nil {
		t.Fatalf("degraded response text should be JSON diagnostic: %v\npayload: %s", err, diagText)
	}

	if !result.IsError {
		t.Fatal("expected degraded projects call to return isError=true")
	}
	if diag.Code != "invalid_config" {
		t.Fatalf("code = %q, want invalid_config", diag.Code)
	}
	if !strings.Contains(diag.Message, "config is invalid") {
		t.Fatalf("message = %q, want invalid-config guidance", diag.Message)
	}
	if !strings.HasSuffix(diag.ConfigPath, "/.weft/config.json") {
		t.Fatalf("config_path = %q, want /.weft/config.json suffix", diag.ConfigPath)
	}
	if len(diag.Issues) == 0 {
		t.Fatal("expected at least one structured issue")
	}
	if diag.Issues[0].Field != "process" {
		t.Fatalf("first issue field = %q, want process", diag.Issues[0].Field)
	}
	if !strings.Contains(result.Content[0].Text, "process") {
		t.Fatalf("text content should mention process, got %+v", result.Content)
	}
}

func TestMCP_AuthLoginAndStatus(t *testing.T) {
	tmpDir := t.TempDir()
	e2eutil.WriteConfigMode(t, tmpDir, "local")
	// Remote storage is isolated by the fixture, not by WEFT_DB.
	e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)

	s := e2eutil.StartMCPInDir(t, "", tmpDir)

	token := e2eutil.MakeE2EJWT(t, "mcp-auth@example.com", time.Now().Add(time.Hour))

	// Login.
	loginRaw := s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})
	loginText := e2eutil.ToolText(t, loginRaw)
	if !strings.Contains(loginText, "logged in") {
		t.Errorf("expected 'logged in' in login result, got: %q", loginText)
	}

	// Status.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Errorf("expected logged_in=true, got: %v", status["logged_in"])
	}
	if status["email"] != "mcp-auth@example.com" {
		t.Errorf("expected email=mcp-auth@example.com, got: %v", status["email"])
	}
}

func TestMCP_AuthLogout(t *testing.T) {
	tmpDir := t.TempDir()
	e2eutil.WriteConfigMode(t, tmpDir, "local")
	// Remote storage is isolated by the fixture, not by WEFT_DB.
	e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)

	s := e2eutil.StartMCPInDir(t, "", tmpDir)

	token := e2eutil.MakeE2EJWT(t, "mcp-logout@example.com", time.Now().Add(time.Hour))

	// Login.
	s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})

	// Logout.
	logoutRaw := s.CallTool("auth", map[string]any{"action": "logout"})
	logoutText := e2eutil.ToolText(t, logoutRaw)
	if !strings.Contains(logoutText, "logged out") {
		t.Errorf("expected 'logged out', got: %q", logoutText)
	}

	// Status should show not logged in.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != false {
		t.Errorf("expected logged_in=false after logout, got: %v", status["logged_in"])
	}
}

func TestMCP_AuthToolInToolsList(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "mcp-test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	s := e2eutil.StartMCPInDir(t, db, tmpDir)

	resp := s.Send("tools/list", map[string]any{})
	var result struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}

	found := false
	for _, tool := range result.Tools {
		if tool.Name == "auth" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("tools/list should include 'auth', got: %+v", result.Tools)
	}
}
