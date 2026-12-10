package runtime

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// mockBFFServer creates a mock BFF server that handles /auth/code-exchange and
// /auth/refresh endpoints. It returns configurable tokens and tracks requests
// for assertions.
type mockBFFServer struct {
	server interface {
		Close()
	}
	url string

	mu                sync.Mutex
	codeExchangeCount int
	refreshCount      int
	lastRefreshToken  string
	lastCode          string
	lastCodeVerifier  string

	// Response configuration
	idToken      string
	refreshToken string
	expiresIn    int
	email        string
	uid          string
	tenantID     string
}

func newMockBFF(t *testing.T) *mockBFFServer {
	t.Helper()
	m := &mockBFFServer{
		idToken:      e2eutil.MakeE2EJWT(t, "bff-user@example.com", time.Now().Add(time.Hour)),
		refreshToken: "mock-refresh-token-v1",
		expiresIn:    3600,
		email:        "bff-user@example.com",
		uid:          "bff-uid-123",
		tenantID:     "tenant-abc",
	}

	srv := e2eutil.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == "/auth/code-exchange" && r.Method == http.MethodPost:
			m.codeExchangeCount++

			var req struct {
				Code         string `json:"code"`
				State        string `json:"state"`
				CodeVerifier string `json:"code_verifier"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "invalid_request",
					"error_description": "malformed request body",
				})
				return
			}
			m.lastCode = req.Code
			m.lastCodeVerifier = req.CodeVerifier

			_ = json.NewEncoder(w).Encode(map[string]any{
				"id_token":      m.idToken,
				"refresh_token": m.refreshToken,
				"expires_in":    m.expiresIn,
				"token_type":    "Bearer",
				"user": map[string]any{
					"uid":       m.uid,
					"email":     m.email,
					"tenant_id": m.tenantID,
					"tenant_memberships": []map[string]any{
						{"tenant_id": m.tenantID, "role": "owner", "status": "active"},
					},
				},
			})

		case r.URL.Path == "/auth/refresh" && r.Method == http.MethodPost:
			m.refreshCount++

			var req struct {
				RefreshToken string `json:"refresh_token"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "invalid_request",
					"error_description": "malformed request body",
				})
				return
			}
			m.lastRefreshToken = req.RefreshToken

			// Return a new token with fresh expiry.
			newToken := e2eutil.MakeE2EJWT(t, m.email, time.Now().Add(time.Hour))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id_token":      newToken,
				"refresh_token": "mock-refresh-token-v2",
				"expires_in":    3600,
				"token_type":    "Bearer",
			})

		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "not_found",
				"error_description": "unknown endpoint",
			})
		}
	}))
	m.server = srv
	m.url = srv.URL

	t.Cleanup(func() { m.server.Close() })
	return m
}

func (m *mockBFFServer) URL() string {
	return m.url
}

func (m *mockBFFServer) getCodeExchangeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.codeExchangeCount
}

// startMCPWithBFF launches an MCP session with the mock BFF configured.
// It sets HOME to a temp directory to isolate the session store, and
// sets WEFT_API_URL to the mock BFF server URL.
func startMCPWithBFF(t *testing.T, tmpDir, apiURL string) *e2eutil.MCPSession {
	t.Helper()

	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)
	e2eutil.WriteConfigMode(t, tmpDir, "local")
	if _, err := os.Stat(filepath.Join(weftDir, "plugins", "example-cloud", "plugin.json")); os.IsNotExist(err) {
		e2eutil.InstallMockExampleCloudPlugin(t, tmpDir)
	}

	// This provider owns remote storage; isolation comes from HOME and the
	// fixture server, not an unsupported explicit WEFT_DB selection.
	return e2eutil.StartMCPWithEnv(t, "", tmpDir,
		"HOME="+tmpDir,
		"WEFT_API_URL="+apiURL,
		// Clear any env tokens that could leak from the real environment.
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
		"WEFT_MODE=",
	)
}

// TestBFF_LoginWithToken_ModeUpgrade verifies that MCP auth login with a token
// when WEFT_API_URL is set upgrades the mode to cloud. The mock BFF is running but
// paste-token login does not call it (it parses the JWT locally).
func TestBFF_LoginWithToken_ModeUpgrade(t *testing.T) {
	mock := newMockBFF(t)
	tmpDir := t.TempDir()

	s := startMCPWithBFF(t, tmpDir, mock.URL())

	token := e2eutil.MakeE2EJWT(t, "bff-login@example.com", time.Now().Add(time.Hour))

	// Login with paste-token.
	loginRaw := s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})
	loginText := e2eutil.ToolText(t, loginRaw)
	if !strings.Contains(loginText, "logged in") {
		t.Errorf("expected 'logged in' in response, got: %q", loginText)
	}
	if !strings.Contains(loginText, "bff-login@example.com") {
		t.Errorf("expected email in response, got: %q", loginText)
	}

	// Verify: paste-token login should NOT call the BFF code-exchange endpoint.
	if count := mock.getCodeExchangeCount(); count != 0 {
		t.Errorf("paste-token login should not call code-exchange, got %d calls", count)
	}

	// Verify: auth status shows logged in.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Errorf("expected logged_in=true, got: %v", status["logged_in"])
	}
	if status["email"] != "bff-login@example.com" {
		t.Errorf("expected email=bff-login@example.com, got: %v", status["email"])
	}
}

// TestBFF_AuthStatus_ReturnsCorrectState verifies that auth status returns the
// correct state at each stage: not logged in, logged in, and after logout.
func TestBFF_AuthStatus_ReturnsCorrectState(t *testing.T) {
	mock := newMockBFF(t)
	tmpDir := t.TempDir()

	s := startMCPWithBFF(t, tmpDir, mock.URL())

	// Stage 1: Not logged in.
	raw := s.CallTool("auth", map[string]any{"action": "status"})
	status1 := e2eutil.ToolObject(t, raw)
	if status1["logged_in"] != false {
		t.Errorf("stage 1: expected logged_in=false, got: %v", status1["logged_in"])
	}
	if status1["configured"] != true {
		t.Errorf("stage 1: expected configured=true (WEFT_API_URL set), got: %v", status1["configured"])
	}

	// Stage 2: Log in.
	token := e2eutil.MakeE2EJWT(t, "status-test@example.com", time.Now().Add(time.Hour))
	s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})

	raw2 := s.CallTool("auth", map[string]any{"action": "status"})
	status2 := e2eutil.ToolObject(t, raw2)
	if status2["logged_in"] != true {
		t.Errorf("stage 2: expected logged_in=true, got: %v", status2["logged_in"])
	}
	if status2["email"] != "status-test@example.com" {
		t.Errorf("stage 2: expected email=status-test@example.com, got: %v", status2["email"])
	}
	if status2["token_valid"] != true {
		t.Errorf("stage 2: expected token_valid=true, got: %v", status2["token_valid"])
	}
	if status2["auth_method"] != "token" {
		t.Errorf("stage 2: expected auth_method=token (paste-token), got: %v", status2["auth_method"])
	}

	// Stage 3: Log out.
	s.CallTool("auth", map[string]any{"action": "logout"})

	raw3 := s.CallTool("auth", map[string]any{"action": "status"})
	status3 := e2eutil.ToolObject(t, raw3)
	if status3["logged_in"] != false {
		t.Errorf("stage 3: expected logged_in=false after logout, got: %v", status3["logged_in"])
	}
}

// TestBFF_Logout_ClearsSession verifies that auth logout clears the session
// both in-memory and on disk, so subsequent status checks show not logged in.
func TestBFF_Logout_ClearsSession(t *testing.T) {
	mock := newMockBFF(t)
	tmpDir := t.TempDir()

	s := startMCPWithBFF(t, tmpDir, mock.URL())

	token := e2eutil.MakeE2EJWT(t, "logout-bff@example.com", time.Now().Add(time.Hour))

	// Login.
	s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})

	// Verify logged in.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Fatal("expected logged in before logout")
	}

	// Logout.
	logoutRaw := s.CallTool("auth", map[string]any{"action": "logout"})
	logoutText := e2eutil.ToolText(t, logoutRaw)
	if !strings.Contains(logoutText, "logged out") {
		t.Errorf("expected 'logged out', got: %q", logoutText)
	}

	// Verify session file is cleared.
	sessionPath := filepath.Join(tmpDir, ".weft", "session.json")
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Errorf("session file should be removed after logout, stat err: %v", err)
	}

	// Status should show not logged in.
	statusRaw2 := s.CallTool("auth", map[string]any{"action": "status"})
	status2 := e2eutil.ToolObject(t, statusRaw2)
	if status2["logged_in"] != false {
		t.Errorf("expected logged_in=false after logout, got: %v", status2["logged_in"])
	}
}

// TestBFF_Persistence_AcrossRestart verifies that an auth session persists
// across MCP process restarts. Login in one session, kill it, start a new
// session, and verify status shows logged in.
func TestBFF_Persistence_AcrossRestart(t *testing.T) {
	mock := newMockBFF(t)
	tmpDir := t.TempDir()

	// Session 1: Login.
	s1 := startMCPWithBFF(t, tmpDir, mock.URL())

	token := e2eutil.MakeE2EJWT(t, "persist-bff@example.com", time.Now().Add(time.Hour))
	loginRaw := s1.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})
	loginText := e2eutil.ToolText(t, loginRaw)
	if !strings.Contains(loginText, "logged in") {
		t.Fatalf("session 1 login failed: %q", loginText)
	}

	// Kill session 1 by closing its stdin (triggers clean shutdown).
	_ = s1.Stdin.Close()
	_ = s1.Cmd.Wait() // Wait for process to exit.

	// Session 2: New process, same tmpDir (same HOME -> same session file).
	s2 := startMCPWithBFF(t, tmpDir, mock.URL())

	// Status in new session should show logged in with the same email.
	statusRaw := s2.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != true {
		t.Errorf("expected logged_in=true after restart, got: %v", status["logged_in"])
	}
	if status["email"] != "persist-bff@example.com" {
		t.Errorf("expected email=persist-bff@example.com after restart, got: %v", status["email"])
	}
}

// TestBFF_LoginLogoutPersistence verifies the full cycle: login, check
// session file exists, logout, check session file removed, restart,
// verify not logged in.
func TestBFF_LoginLogoutPersistence(t *testing.T) {
	mock := newMockBFF(t)
	tmpDir := t.TempDir()

	s := startMCPWithBFF(t, tmpDir, mock.URL())

	token := e2eutil.MakeE2EJWT(t, "cycle@example.com", time.Now().Add(time.Hour))

	// Login.
	s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})

	// Core should not write auth session files; the plugin owns persistence.
	sessionPath := filepath.Join(tmpDir, ".weft", "session.json")
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Fatalf("core session file should not exist after plugin login, stat err: %v", err)
	}

	// Logout.
	s.CallTool("auth", map[string]any{"action": "logout"})

	// Core session file should still be absent.
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Errorf("core session file should remain absent after logout, stat err: %v", err)
	}

	// Kill and restart.
	_ = s.Stdin.Close()
	_ = s.Cmd.Wait() // Wait for process to exit.

	s2 := startMCPWithBFF(t, tmpDir, mock.URL())

	// Status should show not logged in.
	statusRaw := s2.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["logged_in"] != false {
		t.Errorf("expected logged_in=false after logout+restart, got: %v", status["logged_in"])
	}
}

// TestBFF_NoBFFURL_AuthRequiresProvider verifies that without an active auth
// provider, MCP auth remains discoverable but is not configured for either
// token or browser login.
func TestBFF_NoBFFURL_AuthRequiresProvider(t *testing.T) {
	tmpDir := t.TempDir()
	db := filepath.Join(tmpDir, "test.db")
	weftDir := filepath.Join(tmpDir, ".weft")
	_ = os.MkdirAll(weftDir, 0o755)

	// Start without WEFT_API_URL.
	s := e2eutil.StartMCPWithEnv(t, db, tmpDir,
		"WEFT_API_URL=",
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
		"WEFT_MODE=",
	)

	// Status should show configured=false because no auth provider is active.
	statusRaw := s.CallTool("auth", map[string]any{"action": "status"})
	status := e2eutil.ToolObject(t, statusRaw)
	if status["configured"] != false {
		t.Errorf("expected configured=false without an auth provider, got: %v", status["configured"])
	}
	if status["logged_in"] != false {
		t.Errorf("expected logged_in=false before login, got: %v", status["logged_in"])
	}

	// Paste-token login should fail without an active auth provider.
	token := e2eutil.MakeE2EJWT(t, "no-bff@example.com", time.Now().Add(time.Hour))
	loginRaw := s.CallTool("auth", map[string]any{
		"action": "login",
		"token":  token,
	})
	loginResult := e2eutil.ParseToolResult(t, loginRaw)
	if !loginResult.IsError {
		t.Error("paste-token login without an auth provider should be an error")
	}
	if len(loginResult.Content) > 0 && !strings.Contains(loginResult.Content[0].Text, "not configured") {
		t.Errorf("expected 'not configured' error for paste-token login, got: %q", loginResult.Content[0].Text)
	}

	// Browser login (no token) should also fail.
	browserRaw := s.CallTool("auth", map[string]any{
		"action": "login",
	})
	browserResult := e2eutil.ParseToolResult(t, browserRaw)
	if !browserResult.IsError {
		t.Error("browser login without WEFT_API_URL should be an error")
	}
	if len(browserResult.Content) > 0 && !strings.Contains(browserResult.Content[0].Text, "not configured") {
		t.Errorf("expected 'not configured' error for browser login, got: %q", browserResult.Content[0].Text)
	}
}
