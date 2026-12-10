package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/auth"
)

type authClientMockTransport struct {
	responses map[string]json.RawMessage
	errors    map[string]*ProtocolError
	requests  []string
}

func (m *authClientMockTransport) Send(_ context.Context, req *Request) (*Response, error) {
	m.requests = append(m.requests, req.Method)
	if protocolErr, ok := m.errors[req.Method]; ok {
		return &Response{
			Type:      TypeResponse,
			RequestID: req.RequestID,
			Error:     protocolErr,
		}, nil
	}
	result, ok := m.responses[req.Method]
	if !ok {
		return &Response{
			Type:      TypeResponse,
			RequestID: req.RequestID,
			Error:     &ProtocolError{Code: "UNKNOWN_METHOD", Message: "unexpected auth method: " + req.Method},
		}, nil
	}
	return &Response{Type: TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (m *authClientMockTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (m *authClientMockTransport) Close() error { return nil }

func newAuthClientTestRouter(transport Transport) *ComponentRouter {
	pm := NewPluginManager()
	pm.InsertTestPlugin("auth-plugin", &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{Name: "auth-plugin"},
			Source:   SourceUser,
		},
		Transport:   transport,
		State:       StateActive,
		ActiveComps: map[string]bool{"auth": true},
	})
	return NewComponentRouter(pm)
}

func TestPluginAuthClient_GetValidTokenDelegatesRefreshToPlugin(t *testing.T) {
	expiry := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	sessionJSON, err := json.Marshal(auth.Session{
		IDToken:   "plugin-owned-token",
		ExpiresAt: expiry,
		Email:     "user@example.com",
	})
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"refresh": sessionJSON,
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	token, err := client.GetValidToken(context.Background())
	if err != nil {
		t.Fatalf("GetValidToken: %v", err)
	}
	if token != "plugin-owned-token" {
		t.Fatalf("token = %q, want plugin-owned-token", token)
	}
	if len(transport.requests) != 1 || transport.requests[0] != "refresh" {
		t.Fatalf("auth methods = %v, want [refresh]", transport.requests)
	}
}

func TestPluginAuthClient_StatusMethodsDelegateToPluginStatus(t *testing.T) {
	statusJSON, err := json.Marshal(map[string]any{
		"authenticated":     true,
		"email":             "user@example.com",
		"tenant_id":         "tenant-1",
		"has_refresh_token": true,
	})
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"status": statusJSON,
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	if !client.IsAuthenticated() {
		t.Fatal("IsAuthenticated() = false, want true")
	}
	if !client.HasSession() {
		t.Fatal("HasSession() = false, want true")
	}
	if len(transport.requests) != 2 || transport.requests[0] != "status" || transport.requests[1] != "status" {
		t.Fatalf("auth methods = %v, want [status status]", transport.requests)
	}
}

func TestLogin_AlreadyAuthenticated_NoBrowser(t *testing.T) {
	sessionJSON := mustMarshalAuthSession(t, auth.Session{
		IDToken:   "already-valid-token",
		ExpiresAt: time.Now().Add(2 * time.Hour),
		Email:     "user@example.com",
	})
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"refresh": sessionJSON,
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	restore := stubLoginSeams(true, func(string) error {
		t.Fatal("openLoginBrowser should not be called for an existing valid session")
		return nil
	})
	defer restore()

	session, err := client.Login(context.Background(), &bytes.Buffer{})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if session.IDToken != "already-valid-token" {
		t.Fatalf("IDToken = %q, want already-valid-token", session.IDToken)
	}
	if got, want := transport.requests, []string{"refresh"}; !equalStringSlices(got, want) {
		t.Fatalf("auth methods = %v, want %v", got, want)
	}
}

func TestLogin_Interactive_BeginThenComplete(t *testing.T) {
	loginURL := "https://web.example.com/login?state=abc"
	beginJSON := mustMarshalJSON(t, loginBeginResult{
		LoginURL:      loginURL,
		SessionHandle: "handle-1",
		ExpiresAt:     time.Now().Add(10 * time.Minute),
	})
	sessionJSON := mustMarshalAuthSession(t, auth.Session{
		IDToken:   "completed-token",
		ExpiresAt: time.Now().Add(2 * time.Hour),
		Email:     "user@example.com",
	})
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"login_begin":    beginJSON,
			"login_complete": sessionJSON,
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	var openedURL string
	restore := stubLoginSeams(true, func(url string) error {
		openedURL = url
		return nil
	})
	defer restore()

	var output bytes.Buffer
	session, err := client.Login(context.Background(), &output)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if session.IDToken != "completed-token" {
		t.Fatalf("IDToken = %q, want completed-token", session.IDToken)
	}
	if openedURL != loginURL {
		t.Fatalf("opened URL = %q, want %q", openedURL, loginURL)
	}
	if !strings.Contains(output.String(), loginURL) {
		t.Fatalf("output %q does not contain login URL", output.String())
	}
	if got, want := transport.requests, []string{"refresh", "login_begin", "login_complete"}; !equalStringSlices(got, want) {
		t.Fatalf("auth methods = %v, want %v", got, want)
	}
}

func TestLogin_BrowserOpenFailure_StillCompletes(t *testing.T) {
	loginURL := "https://web.example.com/login?state=abc"
	beginJSON := mustMarshalJSON(t, loginBeginResult{
		LoginURL:      loginURL,
		SessionHandle: "handle-1",
	})
	sessionJSON := mustMarshalAuthSession(t, auth.Session{
		IDToken:   "completed-token",
		ExpiresAt: time.Now().Add(2 * time.Hour),
	})
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"login_begin":    beginJSON,
			"login_complete": sessionJSON,
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	restore := stubLoginSeams(true, func(string) error {
		return errors.New("browser unavailable")
	})
	defer restore()

	var output bytes.Buffer
	session, err := client.Login(context.Background(), &output)
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if session.IDToken != "completed-token" {
		t.Fatalf("IDToken = %q, want completed-token", session.IDToken)
	}
	if !strings.Contains(output.String(), "Could not open browser automatically") {
		t.Fatalf("output %q does not mention browser open failure", output.String())
	}
	if got, want := transport.requests, []string{"refresh", "login_begin", "login_complete"}; !equalStringSlices(got, want) {
		t.Fatalf("auth methods = %v, want %v", got, want)
	}
}

func TestLogin_MissingLoginBegin_FallsBackToLegacy(t *testing.T) {
	sessionJSON := mustMarshalAuthSession(t, auth.Session{
		IDToken:   "legacy-token",
		ExpiresAt: time.Now().Add(2 * time.Hour),
	})
	transport := &authClientMockTransport{
		responses: map[string]json.RawMessage{
			"login": sessionJSON,
		},
		errors: map[string]*ProtocolError{
			"login_begin": {Code: "HANDLER_ERROR", Message: "unknown auth method: \"login_begin\""},
		},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	restore := stubLoginSeams(true, func(string) error {
		t.Fatal("openLoginBrowser should not be called during legacy fallback")
		return nil
	})
	defer restore()

	session, err := client.Login(context.Background(), &bytes.Buffer{})
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if session.IDToken != "legacy-token" {
		t.Fatalf("IDToken = %q, want legacy-token", session.IDToken)
	}
	if got, want := transport.requests, []string{"refresh", "login_begin", "login"}; !equalStringSlices(got, want) {
		t.Fatalf("auth methods = %v, want %v", got, want)
	}
}

func TestLogin_NonTTY_NoNetworkLoginCall(t *testing.T) {
	transport := &authClientMockTransport{}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	restore := stubLoginSeams(false, func(string) error {
		t.Fatal("openLoginBrowser should not be called for non-TTY login")
		return nil
	})
	defer restore()

	_, err := client.Login(context.Background(), &bytes.Buffer{})
	if err == nil {
		t.Fatal("Login returned nil error, want terminal-required error")
	}
	if !strings.Contains(err.Error(), "interactive browser login requires a terminal") {
		t.Fatalf("error = %v, want terminal-required error", err)
	}
	if got, want := transport.requests, []string{"refresh"}; !equalStringSlices(got, want) {
		t.Fatalf("auth methods = %v, want %v", got, want)
	}
}

func TestLogin_RejectsNonWebLoginURL(t *testing.T) {
	beginJSON := mustMarshalJSON(t, loginBeginResult{
		LoginURL:      "javascript:alert(1)",
		SessionHandle: "handle-1",
	})
	transport := &authClientMockTransport{
		errors:    map[string]*ProtocolError{"refresh": {Code: "UNAUTHENTICATED", Message: "no session"}},
		responses: map[string]json.RawMessage{"login_begin": beginJSON},
	}
	client := NewPluginAuthClient(newAuthClientTestRouter(transport), "https://api.example.com")

	restore := stubLoginSeams(true, func(string) error {
		t.Fatal("openLoginBrowser must not be called for a non-web login URL")
		return nil
	})
	defer restore()

	var out bytes.Buffer
	_, err := client.Login(context.Background(), &out)
	if err == nil {
		t.Fatal("Login returned nil error, want rejection of non-web URL")
	}
	// The malicious URL must never be printed or completed.
	if strings.Contains(out.String(), "javascript:") {
		t.Fatalf("non-web URL was displayed: %q", out.String())
	}
	for _, m := range transport.requests {
		if m == "login_complete" {
			t.Fatal("login_complete must not be called after URL validation fails")
		}
	}
}

func stubLoginSeams(interactive bool, opener func(string) error) func() {
	origTerminal := isLoginTerminal
	origOpen := openLoginBrowser
	isLoginTerminal = func() bool { return interactive }
	openLoginBrowser = opener
	return func() {
		isLoginTerminal = origTerminal
		openLoginBrowser = origOpen
	}
}

func mustMarshalAuthSession(t *testing.T, session auth.Session) json.RawMessage {
	t.Helper()
	return mustMarshalJSON(t, session)
}

func mustMarshalJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal JSON: %v", err)
	}
	return data
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestRouteAuthComponentProtocolRefusal(t *testing.T) {
	wire := &ProtocolError{
		Code:    "UNAUTHORIZED",
		Message: "session expired",
		Details: map[string]any{"next_action": "retry after recovery"},
	}
	router := newAuthClientTestRouter(&authClientMockTransport{
		errors: map[string]*ProtocolError{"refresh": wire},
	})
	_, err := routeAuthComponent(t.Context(), router, "refresh", nil)
	t.Run("message", func(t *testing.T) {
		if err == nil || err.Error() != "session expired" {
			t.Fatalf("error = %q, want %q", err, "session expired")
		}
	})
	t.Run("code_and_details", func(t *testing.T) {
		var refusal *ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatalf("errors.As(*ProtocolError) = false for %v", err)
		}
		if refusal.Code != "UNAUTHORIZED" || refusal.Details["next_action"] != "retry after recovery" {
			t.Errorf("code = %q, next_action = %v", refusal.Code, refusal.Details["next_action"])
		}
	})
}
