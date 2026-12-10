package plugin

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/gotestenv"

	"wefthq.dev/weft/core/auth"
)

// buildAuthPlugin compiles a minimal Go binary that speaks the weft stdio
// plugin protocol and owns its auth state internally.
func buildAuthPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "auth-plugin")

	program := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"time"
)

type session struct {
	IDToken         string    ` + "`" + `json:"id_token"` + "`" + `
	RefreshToken    string    ` + "`" + `json:"refresh_token,omitempty"` + "`" + `
	ExpiresAt       time.Time ` + "`" + `json:"expires_at"` + "`" + `
	UserID          string    ` + "`" + `json:"user_id"` + "`" + `
	Email           string    ` + "`" + `json:"email"` + "`" + `
	TenantID        string    ` + "`" + `json:"tenant_id"` + "`" + `
}

type status struct {
	Authenticated   bool      ` + "`" + `json:"authenticated"` + "`" + `
	Email           string    ` + "`" + `json:"email,omitempty"` + "`" + `
	TenantID        string    ` + "`" + `json:"tenant_id,omitempty"` + "`" + `
	ExpiresAt       time.Time ` + "`" + `json:"expires_at,omitempty"` + "`" + `
	HasRefreshToken bool      ` + "`" + `json:"has_refresh_token"` + "`" + `
}

var current *session

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 1024*1024), 1024*1024)
	for scanner.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}

		switch msg["type"] {
		case "init":
			resp := map[string]interface{}{
				"type":             "init_response",
				"name":             "test-auth-plugin",
				"version":          "1.0.0",
				"components":       []string{"auth"},
				"protocol_version": "1.0",
			}
			data, _ := json.Marshal(resp)
			fmt.Println(string(data))
		case "request":
			handleRequest(msg)
		case "shutdown":
			os.Exit(0)
		}
	}
}

func handleRequest(msg map[string]interface{}) {
	reqID, _ := msg["request_id"].(string)
	method, _ := msg["method"].(string)

	var result interface{}
	var errMsg string

	switch method {
	case "login":
		result = saveSession("interactive-tok-abc", "interactive@example.com", "tenant-int-1")
	case "login_with_token":
		var params struct {
			Token string ` + "`" + `json:"token"` + "`" + `
		}
		if raw, ok := msg["params"]; ok {
			if rawBytes, err := json.Marshal(raw); err == nil {
				json.Unmarshal(rawBytes, &params)
			}
		}
		if params.Token == "" {
			errMsg = "token is required"
		} else {
			result = saveSession(params.Token, "token-user@example.com", "tenant-tok-1")
		}
	case "refresh":
		if current == nil {
			errMsg = "not authenticated"
		} else {
			current.IDToken = "refreshed-tok-xyz"
			current.RefreshToken = "new-refresh-token"
			current.ExpiresAt = time.Now().Add(2 * time.Hour).Truncate(time.Second)
			result = current
		}
	case "status":
		if current == nil {
			result = status{}
		} else {
			result = status{
				Authenticated:   true,
				Email:           current.Email,
				TenantID:        current.TenantID,
				ExpiresAt:       current.ExpiresAt,
				HasRefreshToken: current.RefreshToken != "",
			}
		}
	case "logout":
		current = nil
		result = map[string]bool{"ok": true}
	default:
		errMsg = fmt.Sprintf("unknown auth method: %q", method)
	}

	resp := map[string]interface{}{
		"type":       "response",
		"request_id": reqID,
	}
	if errMsg != "" {
		resp["error"] = map[string]interface{}{
			"code":    "HANDLER_ERROR",
			"message": errMsg,
		}
	} else {
		resultBytes, _ := json.Marshal(result)
		resp["result"] = json.RawMessage(resultBytes)
	}
	data, _ := json.Marshal(resp)
	fmt.Println(string(data))
}

func saveSession(token, email, tenantID string) session {
	s := session{
		IDToken:      token,
		RefreshToken: "refresh-token",
		ExpiresAt:    time.Now().Add(time.Hour).Truncate(time.Second),
		UserID:       "user-1",
		Email:        email,
		TenantID:     tenantID,
	}
	current = &s
	return s
}
`

	if err := os.WriteFile(src, []byte(program), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Env = gotestenv.NoTelemetry(t, os.Environ(), os.Getenv("HOME"))
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("building auth plugin: %v", err)
	}

	return bin
}

func setupAuthPluginStack(t *testing.T) (*PluginAuthClient, func()) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())

	binary := buildAuthPlugin(t)
	pluginsDir := t.TempDir()
	pluginDir := filepath.Join(pluginsDir, ".weft", "plugins", "test-auth")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}

	manifest := `name: test-auth-plugin
version: 1.0.0
transport: stdio
binary: ` + binary + `
components:
  auth:
    enabled: true
`
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	discovered, err := Discover(pluginsDir)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(discovered) != 1 {
		t.Fatalf("expected 1 discovered plugin, got %d", len(discovered))
	}

	mgr := NewPluginManager()
	if err := mgr.Load(discovered); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := mgr.Activate("test-auth-plugin", []string{"auth"}); err != nil {
		t.Fatalf("Activate: %v", err)
	}

	cleanup := func() { _ = mgr.Close() }
	return NewPluginAuthClient(NewComponentRouter(mgr), "https://api.example.com"), cleanup
}

func TestAuthPluginIntegration_LoginWithTokenAndRefresh(t *testing.T) {
	client, cleanup := setupAuthPluginStack(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, err := client.LoginWithToken(ctx, "my-opaque-token-123")
	if err != nil {
		t.Fatalf("LoginWithToken: %v", err)
	}
	if session.IDToken != "my-opaque-token-123" {
		t.Fatalf("id_token = %q, want my-opaque-token-123", session.IDToken)
	}
	if session.Email != "token-user@example.com" {
		t.Fatalf("email = %q, want token-user@example.com", session.Email)
	}
	// Session.TenantID has been removed from auth.Session; the cloud plugin
	// still returns tenant_id in the JSON but it is now silently ignored on
	// the host side. Tenant resolution is done via JWT id_token claims.
	_ = session.Email // used for side-effect: keeps compiler happy below

	token, err := client.GetValidToken(ctx)
	if err != nil {
		t.Fatalf("GetValidToken: %v", err)
	}
	if token != "refreshed-tok-xyz" {
		t.Fatalf("refreshed token = %q, want refreshed-tok-xyz", token)
	}
}

func TestAuthPluginIntegration_StatusAndLogoutStayPluginOwned(t *testing.T) {
	client, cleanup := setupAuthPluginStack(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	restore := stubLoginSeams(true, func(string) error {
		t.Fatal("openLoginBrowser should not be called during legacy fallback")
		return nil
	})
	defer restore()

	if _, err := client.Login(ctx, os.Stdout); err != nil {
		t.Fatalf("Login: %v", err)
	}
	if !client.IsAuthenticated() {
		t.Fatal("IsAuthenticated() = false, want true")
	}
	if !client.HasSession() {
		t.Fatal("HasSession() = false, want true")
	}

	if err := client.Logout(ctx); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if client.IsAuthenticated() {
		t.Fatal("IsAuthenticated() = true after logout, want false")
	}
}

func TestAuthPluginIntegration_NoAuthPluginHasNoFallbackSession(t *testing.T) {
	client := NewPluginAuthClient(NewComponentRouter(NewPluginManager()), "https://api.example.com")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := client.LoginWithToken(ctx, "fallback-token"); err == nil {
		t.Fatal("LoginWithToken without auth plugin succeeded, want error")
	}
	if _, err := client.GetValidToken(ctx); err == nil {
		t.Fatal("GetValidToken without auth plugin succeeded, want error")
	}
}

func TestAuthPluginIntegration_ProtocolMessages(t *testing.T) {
	client, cleanup := setupAuthPluginStack(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	session, err := client.LoginWithToken(ctx, "protocol-test-tok-456")
	if err != nil {
		t.Fatalf("LoginWithToken: %v", err)
	}

	sessionJSON, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}

	var decoded auth.Session
	if err := json.Unmarshal(sessionJSON, &decoded); err != nil {
		t.Fatalf("unmarshal session: %v", err)
	}
	if decoded.IDToken != "protocol-test-tok-456" {
		t.Fatalf("round-trip id_token = %q, want protocol-test-tok-456", decoded.IDToken)
	}
	if decoded.Email != "token-user@example.com" {
		t.Fatalf("round-trip email = %q, want token-user@example.com", decoded.Email)
	}
	if decoded.ExpiresAt.IsZero() {
		t.Fatal("expected non-zero ExpiresAt in round-tripped session")
	}
}
