package mcp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// makeTestJWT creates a minimal JWT with the given claims for testing.
func makeTestJWT(t *testing.T, email string, exp time.Time) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	claims := map[string]any{
		"email": email,
		"exp":   exp.Unix(),
		"sub":   "user-123",
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	payload := base64.RawURLEncoding.EncodeToString(claimsJSON)
	return header + "." + payload + ".fakesig"
}

// memorySessionStore is a simple in-memory SessionStore for testing.
type memorySessionStore struct {
	session *auth.Session
}

func (m *memorySessionStore) Save(session *auth.Session) error {
	m.session = session
	return nil
}

func (m *memorySessionStore) Get() (*auth.Session, error) {
	return m.session, nil
}

func (m *memorySessionStore) Clear() error {
	m.session = nil
	return nil
}

func testResolved(mode string) *config.ResolvedConfig {
	return &config.ResolvedConfig{
		Config:     &config.Config{},
		Mode:       mode,
		Scope:      config.ScopeUser,
		ConfigPath: "/tmp/test/.weft/config.json",
	}
}

type browserAuthenticator interface {
	StartLogin(ctx context.Context, output io.Writer) (*auth.Session, error)
}

type testAuthClient struct {
	mu          sync.Mutex
	store       *memorySessionStore
	browserAuth browserAuthenticator
}

var _ auth.Client = (*testAuthClient)(nil)

func newTestClient() *testAuthClient {
	return &testAuthClient{store: &memorySessionStore{}}
}

func (c *testAuthClient) GetValidToken(context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store.session == nil || !c.store.session.IsValid() {
		return "", auth.ErrUnauthenticated
	}
	return c.store.session.IDToken, nil
}

func (c *testAuthClient) GetSession(context.Context) (*auth.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store.session == nil {
		return nil, auth.ErrUnauthenticated
	}
	return c.store.session, nil
}

func (c *testAuthClient) IsAuthenticated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store.session != nil && c.store.session.IsValid()
}

func (c *testAuthClient) HasSession() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store.session != nil && c.store.session.RefreshToken != ""
}

func (c *testAuthClient) HasAnySession() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.store.session != nil
}

func (c *testAuthClient) Login(ctx context.Context, output io.Writer) (*auth.Session, error) {
	c.mu.Lock()
	browserAuth := c.browserAuth
	c.mu.Unlock()
	if browserAuth == nil {
		return nil, fmt.Errorf("browser authentication is required but not configured")
	}
	session, err := browserAuth.StartLogin(ctx, output)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.store.session = session
	c.mu.Unlock()
	return session, nil
}

func (c *testAuthClient) LoginWithToken(context.Context, string, ...string) (*auth.Session, error) {
	return nil, fmt.Errorf("not implemented")
}

func (c *testAuthClient) Logout(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store.session = nil
	return nil
}

func (c *testAuthClient) HasBrowserAuth() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.browserAuth != nil
}

func newTestAuthTool(t *testing.T) *mcp.AuthTool {
	t.Helper()
	return mcp.NewAuthTool(newJWTAuthClient(t), "", testResolved("basic"))
}

func newTestAuthToolNil(t *testing.T) *mcp.AuthTool {
	t.Helper()
	return mcp.NewAuthTool(nil, "", testResolved("basic"))
}

type jwtAuthClient struct {
	*testAuthClient
	t *testing.T
}

func newJWTAuthClient(t *testing.T) *jwtAuthClient {
	t.Helper()
	return &jwtAuthClient{
		testAuthClient: newTestClient(),
		t:              t,
	}
}

func (c *jwtAuthClient) LoginWithToken(_ context.Context, token string, apiURL ...string) (*auth.Session, error) {
	c.t.Helper()
	session, err := parseTestToken(token)
	if err != nil {
		return nil, err
	}
	if len(apiURL) > 0 {
		session.ApiURL = apiURL[0]
	}
	c.mu.Lock()
	c.store.session = session
	c.mu.Unlock()
	return session, nil
}

func parseTestToken(token string) (*auth.Session, error) {
	session := &auth.Session{IDToken: token}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return session, nil
	}

	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("decode token payload: %w", err)
	}
	var claims struct {
		Email string `json:"email"`
		Sub   string `json:"sub"`
		Exp   int64  `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("decode token claims: %w", err)
	}
	session.Email = claims.Email
	session.UserID = claims.Sub
	if claims.Exp != 0 {
		session.ExpiresAt = time.Unix(claims.Exp, 0)
		if !session.IsValid() {
			return nil, auth.ErrExpired
		}
	}
	return session, nil
}

func callAuthTool(t *testing.T, tool *mcp.AuthTool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	return callAuthToolWithContext(t, context.Background(), tool, args)
}

func callAuthToolWithContext(t *testing.T, ctx context.Context, tool *mcp.AuthTool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "auth"
	req.Params.Arguments = args

	result, err := tool.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

func authResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].(gomcp.TextContent).Text
}

func authStatusMap(t *testing.T, result *gomcp.CallToolResult) map[string]any {
	t.Helper()
	var status map[string]any
	if err := json.Unmarshal([]byte(authResultText(t, result)), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	return status
}

type authTransport struct {
	lastReq  *plugin.Request
	requests []*plugin.Request
	results  map[string]json.RawMessage
	respErrs map[string]*plugin.ProtocolError
	sendErrs map[string]error
}

func (m *authTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	m.lastReq = req
	m.requests = append(m.requests, req)
	if m.sendErrs != nil {
		if err := m.sendErrs[req.Method]; err != nil {
			return nil, err
		}
	}
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		Result:    m.results[req.Method],
		Error:     m.respErrs[req.Method],
		RequestID: req.RequestID,
	}, nil
}

func (m *authTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (m *authTransport) Close() error { return nil }

func newTestRouter(t *testing.T, transport plugin.Transport) *plugin.ComponentRouter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "test-auth-plugin",
			Transport: "stdio",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"auth": &plugin.Component{Enabled: true},
			}),
		},
		Source: plugin.SourceUser,
	}, transport)
	return plugin.NewComponentRouter(pm)
}

func TestAuthTool_Definition(t *testing.T) {
	tool := newTestAuthTool(t)
	def := tool.Definition()
	if def.Name != "auth" {
		t.Errorf("Definition().Name = %q, want %q", def.Name, "auth")
	}
}

func TestAuthTool_StatusNotLoggedIn(t *testing.T) {
	tool := newTestAuthTool(t)
	result := callAuthTool(t, tool, map[string]any{"action": "status"})

	if result.IsError {
		t.Fatalf("status returned error: %s", authResultText(t, result))
	}

	status := authStatusMap(t, result)
	if status["logged_in"] != false {
		t.Error("expected logged_in=false")
	}
}

func TestAuthTool_LoginWithTokenAndStatus(t *testing.T) {
	tool := newTestAuthTool(t)

	token := makeTestJWT(t, "mcp@example.com", time.Now().Add(time.Hour))
	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  token,
	})
	if result.IsError {
		t.Fatalf("login returned error: %s", authResultText(t, result))
	}
	if text := authResultText(t, result); !strings.Contains(text, "mcp@example.com") {
		t.Errorf("login text = %q, want email", text)
	}

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if status["configured"] != true {
		t.Fatalf("configured = %v, want true", status["configured"])
	}
	if status["logged_in"] != true {
		t.Fatalf("logged_in = %v, want true", status["logged_in"])
	}
	if status["email"] != "mcp@example.com" {
		t.Fatalf("email = %v, want mcp@example.com", status["email"])
	}
}

func TestAuthTool_LoginExpiredToken(t *testing.T) {
	tool := newTestAuthTool(t)

	token := makeTestJWT(t, "expired@example.com", time.Now().Add(-time.Hour))
	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  token,
	})
	if !result.IsError {
		t.Fatal("expired login should return isError")
	}
}

func TestAuthTool_LoginNoTokenNoBrowserAuth(t *testing.T) {
	tool := newTestAuthTool(t)

	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
	})
	if !result.IsError {
		t.Fatal("login without token and no browser auth should return isError")
	}
	text := authResultText(t, result)
	if !strings.Contains(text, "interactive browser login is not available from MCP stdio") {
		t.Errorf("error should mention non-interactive MCP login guidance, got: %s", text)
	}
	if !strings.Contains(text, "weft auth login") || !strings.Contains(text, "token") {
		t.Errorf("error should include terminal and token next actions, got: %s", text)
	}
}

func TestAuthTool_LoginNilManager(t *testing.T) {
	tool := newTestAuthToolNil(t)

	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  "some-token",
	})
	if !result.IsError {
		t.Fatal("login with nil manager should return isError")
	}
	text := authResultText(t, result)
	if !strings.Contains(text, "not configured") {
		t.Errorf("error should mention 'not configured', got: %s", text)
	}
}

func TestAuthTool_Logout(t *testing.T) {
	tool := newTestAuthTool(t)

	token := makeTestJWT(t, "logout@example.com", time.Now().Add(time.Hour))
	login := callAuthTool(t, tool, map[string]any{"action": "login", "token": token})
	if login.IsError {
		t.Fatalf("login returned error: %s", authResultText(t, login))
	}

	// Logout.
	result := callAuthTool(t, tool, map[string]any{"action": "logout"})
	if result.IsError {
		t.Fatalf("logout returned error: %s", authResultText(t, result))
	}
	if text := authResultText(t, result); !strings.Contains(text, "logged out") {
		t.Errorf("logout text = %q, want logged out", text)
	}

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if status["logged_in"] != false {
		t.Fatalf("logged_in = %v, want false", status["logged_in"])
	}
}

func TestAuthTool_UnknownAction(t *testing.T) {
	tool := newTestAuthTool(t)
	result := callAuthTool(t, tool, map[string]any{"action": "explode"})

	if !result.IsError {
		t.Fatal("unknown action should return isError")
	}
	text := authResultText(t, result)
	if !strings.Contains(text, "unknown action") {
		t.Errorf("error should contain 'unknown action', got: %s", text)
	}
}

func TestAuthTool_StatusNilManager(t *testing.T) {
	tool := newTestAuthToolNil(t)
	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	if result.IsError {
		t.Fatalf("status with nil manager should not error: %s", authResultText(t, result))
	}

	status := authStatusMap(t, result)
	if status["logged_in"] != false {
		t.Error("expected logged_in=false with nil manager")
	}
	if status["configured"] != false {
		t.Error("expected configured=false with nil manager")
	}
}

func TestAuthTool_RefreshNilManager(t *testing.T) {
	tool := newTestAuthToolNil(t)
	result := callAuthTool(t, tool, map[string]any{"action": "refresh"})
	if !result.IsError {
		t.Fatal("refresh with nil manager should return isError")
	}
}

func TestAuthTool_ForceLogin(t *testing.T) {
	tool := newTestAuthTool(t)

	// Force login with a different token.
	token2 := makeTestJWT(t, "user2@example.com", time.Now().Add(time.Hour))
	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  token2,
		"force":  true,
	})
	if result.IsError {
		t.Fatalf("force login returned error: %s", authResultText(t, result))
	}
	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if status["email"] != "user2@example.com" {
		t.Fatalf("email = %v, want user2@example.com", status["email"])
	}
}

func TestAuthTool_StatusShowsExpiresAt(t *testing.T) {
	tool := newTestAuthTool(t)

	statusResult := callAuthTool(t, tool, map[string]any{"action": "status"})
	status := authStatusMap(t, statusResult)

	if _, ok := status["expires_at"]; ok {
		t.Error("status should not include expires_at without an auth provider")
	}
}

func TestAuthTool_StatusUsesPluginAuthComponent(t *testing.T) {
	tool := newTestAuthToolNil(t)
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"status": json.RawMessage(`{
				"authenticated": true,
				"email": "plugin@example.com",
				"tenant_id": "tenant-plugin",
				"expires_at": "2030-01-02T03:04:05Z",
				"has_refresh_token": true
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	if result.IsError {
		t.Fatalf("plugin status returned error: %s", authResultText(t, result))
	}

	status := authStatusMap(t, result)
	if status["configured"] != true {
		t.Fatalf("configured = %v, want true", status["configured"])
	}
	if status["logged_in"] != true {
		t.Fatalf("logged_in = %v, want true", status["logged_in"])
	}
	if status["email"] != "plugin@example.com" {
		t.Fatalf("email = %v, want plugin@example.com", status["email"])
	}
	// tenant_id is no longer surfaced in MCP auth status; resolution moved to
	// JWT claims in CLI/app layer. Verify the key is absent from the output.
	if _, ok := status["tenant_id"]; ok {
		t.Errorf("tenant_id should be absent from MCP auth status, got %v", status["tenant_id"])
	}
	if status["auth_method"] != "browser" {
		t.Fatalf("auth_method = %v, want browser", status["auth_method"])
	}
	if status["token_valid"] != true {
		t.Fatalf("token_valid = %v, want true", status["token_valid"])
	}
	if status["expires_at"] != "2030-01-02T03:04:05Z" {
		t.Fatalf("expires_at = %v, want 2030-01-02T03:04:05Z", status["expires_at"])
	}
	if transport.lastReq == nil {
		t.Fatal("expected plugin status request to be sent")
	}
	if transport.lastReq.Component != "auth" {
		t.Fatalf("component = %q, want auth", transport.lastReq.Component)
	}
	if transport.lastReq.Method != "status" {
		t.Fatalf("method = %q, want status", transport.lastReq.Method)
	}
}

func TestAuthTool_StatusPrefersPluginAuthComponentOverCoreClient(t *testing.T) {
	client := newJWTAuthClient(t)
	coreToken := makeTestJWT(t, "core@example.com", time.Now().Add(time.Hour))
	if _, err := client.LoginWithToken(context.Background(), coreToken); err != nil {
		t.Fatalf("seed core client: %v", err)
	}
	tool := mcp.NewAuthTool(client, "", testResolved("cloud"))
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"status": json.RawMessage(`{
				"authenticated": true,
				"email": "plugin@example.com",
				"tenant_id": "tenant-plugin",
				"expires_at": "2030-01-02T03:04:05Z",
				"has_refresh_token": true
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	if result.IsError {
		t.Fatalf("status returned error: %s", authResultText(t, result))
	}

	status := authStatusMap(t, result)
	if status["email"] != "plugin@example.com" {
		t.Fatalf("email = %v, want plugin@example.com", status["email"])
	}
	if transport.lastReq == nil || transport.lastReq.Method != "status" {
		t.Fatalf("last plugin method = %v, want status", transport.lastReq)
	}
}

func TestAuthTool_StatusFallsBackWithoutAuthComponent(t *testing.T) {
	tool := newTestAuthTool(t)
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "no-auth-plugin",
			Transport: "stdio",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"gates": &plugin.Component{Enabled: true},
			}),
		},
		Source: plugin.SourceUser,
	}, &authTransport{})
	tool.SetComponentRouter(plugin.NewComponentRouter(pm))

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{"action": "status"}))
	if status["logged_in"] != false {
		t.Fatalf("logged_in = %v, want false", status["logged_in"])
	}
	if status["configured"] != true {
		t.Fatalf("configured = %v, want true", status["configured"])
	}
}

func TestAuthTool_LoginUsesPluginAuthComponent(t *testing.T) {
	tool := newTestAuthToolNil(t)
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"login": json.RawMessage(`{
				"id_token":"plugin-token",
				"email":"plugin-login@example.com",
				"tenant_id":"tenant-plugin"
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  "plugin-token",
	})
	if result.IsError {
		t.Fatalf("plugin login returned error: %s", authResultText(t, result))
	}
	if got := authResultText(t, result); !strings.Contains(got, "plugin-login@example.com") {
		t.Fatalf("login text = %q, want plugin email", got)
	}
	if transport.lastReq == nil {
		t.Fatal("expected plugin login request to be sent")
	}
	if transport.lastReq.Method != "login" {
		t.Fatalf("method = %q, want login", transport.lastReq.Method)
	}

	var params map[string]any
	if err := json.Unmarshal(transport.lastReq.Params, &params); err != nil {
		t.Fatalf("unmarshal login params: %v", err)
	}
	if params["token"] != "plugin-token" {
		t.Fatalf("token param = %v, want plugin-token", params["token"])
	}
}

func TestAuthTool_PluginLoginWithoutTokenReturnsMCPGuidance(t *testing.T) {
	tool := newTestAuthToolNil(t)
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"logout": json.RawMessage(`{"ok":true}`),
			"login":  json.RawMessage(`{"id_token":"plugin-token","email":"plugin-login@example.com"}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"force":  true,
	})
	if !result.IsError {
		t.Fatal("plugin login without token should return isError")
	}

	text := authResultText(t, result)
	if !strings.Contains(text, "interactive browser login is not available from MCP stdio") {
		t.Fatalf("login text = %q, want non-interactive guidance", text)
	}
	if !strings.Contains(text, "weft auth login") || !strings.Contains(text, "token") {
		t.Fatalf("login text = %q, want terminal and token next actions", text)
	}
	if len(transport.requests) != 0 {
		t.Fatalf("plugin requests = %d, want 0; tokenless MCP login must not force logout before failing", len(transport.requests))
	}
}

func TestAuthTool_LoginPrefersPluginAuthComponentOverCoreClient(t *testing.T) {
	client := newJWTAuthClient(t)
	tool := mcp.NewAuthTool(client, "", testResolved("cloud"))
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"login": json.RawMessage(`{
				"id_token":"plugin-token",
				"email":"plugin-login@example.com",
				"tenant_id":"tenant-plugin"
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{
		"action": "login",
		"token":  makeTestJWT(t, "core-login@example.com", time.Now().Add(time.Hour)),
	})
	if result.IsError {
		t.Fatalf("login returned error: %s", authResultText(t, result))
	}
	if got := authResultText(t, result); !strings.Contains(got, "plugin-login@example.com") {
		t.Fatalf("login text = %q, want plugin email", got)
	}
	if transport.lastReq == nil || transport.lastReq.Method != "login" {
		t.Fatalf("last plugin method = %v, want login", transport.lastReq)
	}
}

func TestAuthTool_LogoutUsesPluginAuthComponent(t *testing.T) {
	tool := newTestAuthToolNil(t)
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"logout": json.RawMessage(`{"ok":true}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "logout"})
	if result.IsError {
		t.Fatalf("plugin logout returned error: %s", authResultText(t, result))
	}
	if got := authResultText(t, result); !strings.Contains(got, "logged out") {
		t.Fatalf("logout text = %q, want logged out", got)
	}
	if transport.lastReq == nil || transport.lastReq.Method != "logout" {
		t.Fatalf("last method = %v, want logout", transport.lastReq)
	}
}

func TestAuthTool_LogoutPrefersPluginAuthComponentOverCoreClient(t *testing.T) {
	client := newJWTAuthClient(t)
	coreToken := makeTestJWT(t, "core@example.com", time.Now().Add(time.Hour))
	if _, err := client.LoginWithToken(context.Background(), coreToken); err != nil {
		t.Fatalf("seed core client: %v", err)
	}
	tool := mcp.NewAuthTool(client, "", testResolved("cloud"))
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"logout": json.RawMessage(`{"ok":true}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "logout"})
	if result.IsError {
		t.Fatalf("logout returned error: %s", authResultText(t, result))
	}
	if transport.lastReq == nil || transport.lastReq.Method != "logout" {
		t.Fatalf("last plugin method = %v, want logout", transport.lastReq)
	}
}

func TestAuthTool_RefreshUsesPluginAuthComponent(t *testing.T) {
	tool := newTestAuthToolNil(t)
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"refresh": json.RawMessage(`{
				"id_token":"refreshed-token",
				"expires_at":"2031-02-03T04:05:06Z"
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "refresh"})
	if result.IsError {
		t.Fatalf("plugin refresh returned error: %s", authResultText(t, result))
	}
	if got := authResultText(t, result); !strings.Contains(got, "2031-02-03T04:05:06Z") {
		t.Fatalf("refresh text = %q, want expiry", got)
	}
	if transport.lastReq == nil || transport.lastReq.Method != "refresh" {
		t.Fatalf("last method = %v, want refresh", transport.lastReq)
	}
}

func TestAuthTool_RefreshPrefersPluginAuthComponentOverCoreClient(t *testing.T) {
	client := newJWTAuthClient(t)
	coreToken := makeTestJWT(t, "core@example.com", time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	if _, err := client.LoginWithToken(context.Background(), coreToken); err != nil {
		t.Fatalf("seed core client: %v", err)
	}
	tool := mcp.NewAuthTool(client, "", testResolved("cloud"))
	transport := &authTransport{
		results: map[string]json.RawMessage{
			"refresh": json.RawMessage(`{
				"id_token":"plugin-refreshed-token",
				"expires_at":"2031-02-03T04:05:06Z"
			}`),
		},
	}
	tool.SetComponentRouter(newTestRouter(t, transport))

	result := callAuthTool(t, tool, map[string]any{"action": "refresh"})
	if result.IsError {
		t.Fatalf("refresh returned error: %s", authResultText(t, result))
	}
	if got := authResultText(t, result); !strings.Contains(got, "2031-02-03T04:05:06Z") {
		t.Fatalf("refresh text = %q, want plugin expiry", got)
	}
	if transport.lastReq == nil || transport.lastReq.Method != "refresh" {
		t.Fatalf("last plugin method = %v, want refresh", transport.lastReq)
	}
}

func TestAuthTool_StatusShowsScope(t *testing.T) {
	resolved := &config.ResolvedConfig{
		Config:      &config.Config{},
		Mode:        "local",
		Scope:       config.ScopeProject,
		ConfigPath:  "/fake/project/.weft/config.json",
		ProjectRoot: "/fake/project",
	}
	tool := mcp.NewAuthTool(nil, "", resolved)

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	var status map[string]any
	if err := json.Unmarshal([]byte(authResultText(t, result)), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status["config_scope"] != "project" {
		t.Errorf("config_scope = %v, want %q", status["config_scope"], "project")
	}
	if status["config_path"] != "/fake/project/.weft/config.json" {
		t.Errorf("config_path = %v, want %q", status["config_path"], "/fake/project/.weft/config.json")
	}
	if status["scope_note"] == nil || status["scope_note"] == "" {
		t.Error("scope_note should be non-empty")
	}
}

func TestAuthTool_StatusShowsConfigMode(t *testing.T) {
	tool := mcp.NewAuthTool(nil, "", testResolved("cloud"))

	result := callAuthTool(t, tool, map[string]any{"action": "status"})
	var status map[string]any
	if err := json.Unmarshal([]byte(authResultText(t, result)), &status); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if status["config_mode"] != "cloud" {
		t.Errorf("config_mode = %v, want %q", status["config_mode"], "cloud")
	}
}

func TestAuthTool_StatusVerboseIncludesDiagnostics(t *testing.T) {
	resolved := testResolved("cloud")
	resolved.Scope = config.ScopeProject
	resolved.ProjectRoot = "/fake/project"
	resolved.ConfigPath = "/fake/project/.weft/config.json"
	tool := mcp.NewAuthTool(nil, "", resolved)

	status := authStatusMap(t, callAuthTool(t, tool, map[string]any{
		"action":  "status",
		"verbose": true,
	}))
	diag, ok := status["diagnostics"].(map[string]any)
	if !ok {
		t.Fatalf("diagnostics = %T, want object", status["diagnostics"])
	}
	if diag["project_root"] != "/fake/project" {
		t.Fatalf("diagnostics.project_root = %v, want /fake/project", diag["project_root"])
	}
	if diag["active_config_path"] != "/fake/project/.weft/config.json" {
		t.Fatalf("diagnostics.active_config_path = %v, want project config path", diag["active_config_path"])
	}
	if _, ok := diag["environment"].(map[string]any); !ok {
		t.Fatalf("diagnostics.environment = %T, want object", diag["environment"])
	}
}
