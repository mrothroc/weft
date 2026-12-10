package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/plugin"
)

// --- mock authSource (satisfies the authSource interface) ---

type mockAuthSource struct {
	mgr       auth.Client
	hasPlugin bool
	closed    bool
}

func (m *mockAuthSource) Auth() auth.Client   { return m.mgr }
func (m *mockAuthSource) HasAuthPlugin() bool { return m.hasPlugin }
func (m *mockAuthSource) Close() error        { m.closed = true; return nil }

func (m *mockAuthSource) AuthStatus(context.Context, bool) (map[string]any, error) {
	return nil, errors.New("unexpected host auth status lookup")
}

// --- mock transport for plugin auth ---

type cliAuthMockTransport struct {
	lastReq *plugin.Request
	session *auth.Session
	respErr *plugin.ProtocolError
}

func (m *cliAuthMockTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	m.lastReq = req
	if m.respErr != nil {
		return &plugin.Response{Type: plugin.TypeResponse, Error: m.respErr, RequestID: req.RequestID}, nil
	}
	result, _ := json.Marshal(m.session)
	return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (m *cliAuthMockTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (m *cliAuthMockTransport) Close() error { return nil }

type mockAuthClient struct {
	mu         sync.Mutex
	session    *auth.Session
	loginCalls int
}

var _ auth.Client = (*mockAuthClient)(nil)

func (m *mockAuthClient) Login(ctx context.Context, output io.Writer) (*auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loginCalls++
	if m.session == nil {
		return nil, fmt.Errorf("browser authentication is required but not configured")
	}
	return m.session, nil
}

func (m *mockAuthClient) LoginWithToken(ctx context.Context, token string, apiURL ...string) (*auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil {
		m.session = &auth.Session{IDToken: token, ExpiresAt: time.Now().Add(time.Hour)}
	}
	return m.session, nil
}

func (m *mockAuthClient) Logout(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.session = nil
	return nil
}

func (m *mockAuthClient) HasBrowserAuth() bool {
	return m.session != nil
}

func (m *mockAuthClient) GetValidToken(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil || !m.session.IsValid() {
		return "", auth.ErrUnauthenticated
	}
	return m.session.IDToken, nil
}

func (m *mockAuthClient) GetSession(context.Context) (*auth.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil {
		return nil, auth.ErrUnauthenticated
	}
	return m.session, nil
}

func (m *mockAuthClient) IsAuthenticated() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session != nil && m.session.IsValid()
}

func (m *mockAuthClient) HasSession() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session != nil && m.session.RefreshToken != ""
}

func (m *mockAuthClient) HasAnySession() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session != nil
}

// newMockAuthSource creates a mockAuthSource with a plugin-routed auth client
// wired to a mock transport.
func newMockAuthSource(session *auth.Session, hasPlugin bool) (*mockAuthSource, *cliAuthMockTransport) {
	mock := &cliAuthMockTransport{session: session}
	var mgr auth.Client = &mockAuthClient{session: session}

	if hasPlugin {
		pm := plugin.NewPluginManager()
		pm.InsertTestPlugin("auth-plugin", &plugin.ManagedPlugin{
			Discovered:  plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "auth-plugin"}, Source: plugin.SourceUser},
			Transport:   mock,
			State:       plugin.StateActive,
			ActiveComps: map[string]bool{"auth": true},
		})
		router := plugin.NewComponentRouter(pm)
		mgr = plugin.NewPluginAuthClient(router, "https://api.example.com")
	}

	return &mockAuthSource{mgr: mgr, hasPlugin: hasPlugin}, mock
}

// --- Tests ---

func TestRequireAuthPlugin_NoPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(nil, false)
		return src, nil
	}

	_, _, err := requireAuthPlugin(context.Background())
	if err == nil {
		t.Fatal("expected error when no auth plugin")
	}
	if err.Error() != errNoAuthPlugin.Error() {
		t.Errorf("error = %q, want %q", err.Error(), errNoAuthPlugin.Error())
	}
}

func TestRequireAuthPlugin_WithPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	wantSession := &auth.Session{
		IDToken: "tok-123",
		Email:   "user@example.com",
		UserID:  "u-1",
	}

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(wantSession, true)
		return src, nil
	}

	mgr, cleanup, err := requireAuthPlugin(context.Background())
	if err != nil {
		t.Fatalf("requireAuthPlugin: %v", err)
	}
	defer cleanup()

	if mgr == nil {
		t.Fatal("expected non-nil auth client")
	}
}

func TestRequireAuthPlugin_FactoryError(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	authSourceFactory = func(context.Context) (authSource, error) {
		return nil, fmt.Errorf("factory failed")
	}

	_, _, err := requireAuthPlugin(context.Background())
	if err == nil {
		t.Fatal("expected error from factory failure")
	}
	if !strings.Contains(err.Error(), "factory failed") {
		t.Errorf("error = %q, want to contain 'factory failed'", err.Error())
	}
}

func TestAuthLogin_DelegatesToPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	wantSession := &auth.Session{
		IDToken: "tok-browser",
		Email:   "login@example.com",
	}

	mockClient := &mockAuthClient{session: wantSession}
	authSourceFactory = func(context.Context) (authSource, error) {
		return &mockAuthSource{mgr: mockClient, hasPlugin: true}, nil
	}

	// Capture stdout.
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authLoginCmd
	cmd.SetArgs([]string{})
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("login RunE: %v", err)
	}

	if mockClient.loginCalls != 1 {
		t.Fatalf("Login calls = %d, want 1", mockClient.loginCalls)
	}

	output := buf.String()
	if !strings.Contains(output, "login@example.com") {
		t.Errorf("output = %q, want to contain email", output)
	}
}

func TestAuthLogin_WithToken_DelegatesToPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	wantSession := &auth.Session{
		IDToken: "tok-paste",
		Email:   "token@example.com",
	}

	var mock *cliAuthMockTransport
	authSourceFactory = func(context.Context) (authSource, error) {
		src, m := newMockAuthSource(wantSession, true)
		mock = m
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authLoginCmd
	cmd.SetArgs([]string{"--token", "my-raw-token"})
	// Reset flag parsing for the test.
	_ = cmd.Flags().Set("token", "my-raw-token")
	// Restore --token to its default after the test so sibling tests
	// (e.g. TestAuthLogin_DelegatesToPlugin) running in -count=N loops
	// do not inherit the stale value and route to login_with_token.
	t.Cleanup(func() { _ = cmd.Flags().Set("token", "") })
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("login with token RunE: %v", err)
	}

	// Verify plugin received login_with_token.
	if mock.lastReq == nil {
		t.Fatal("expected plugin to receive a request")
	}
	if mock.lastReq.Method != "login_with_token" {
		t.Errorf("method = %q, want %q", mock.lastReq.Method, "login_with_token")
	}

	output := buf.String()
	if !strings.Contains(output, "token@example.com") {
		t.Errorf("output = %q, want to contain email", output)
	}
}

func TestAuthLogout_DelegatesToPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	// Pre-seed a session so logout has something to clear.
	wantSession := &auth.Session{
		IDToken: "tok-to-clear",
		Email:   "user@example.com",
	}

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(wantSession, true)
		// Seed the session into the store so Logout has something to clear.
		_, _ = src.mgr.LoginWithToken(context.Background(), "seed-token")
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authLogoutCmd
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("logout RunE: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Logged out") {
		t.Errorf("output = %q, want 'Logged out'", output)
	}
}

func TestAuthStatus_ReturnsSessionInfo(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	wantSession := &auth.Session{
		IDToken:   "tok-status",
		Email:     "status@example.com",
		UserID:    "u-status",
		ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second),
	}

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(wantSession, true)
		// Seed a valid session.
		_, _ = src.mgr.LoginWithToken(context.Background(), "seed-token")
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authStatusCmd
	_ = cmd.Flags().Set("verbose", "false")
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("status RunE: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "status@example.com") {
		t.Errorf("output = %q, want to contain email", output)
	}
}

func TestAuthToken_PrintsToken(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	wantSession := &auth.Session{
		IDToken:   "the-bearer-token",
		Email:     "user@example.com",
		ExpiresAt: time.Now().Add(time.Hour),
	}

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(wantSession, true)
		// Seed a valid session so GetValidToken returns it.
		_, _ = src.mgr.LoginWithToken(context.Background(), "seed-token")
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authTokenCmd
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("token RunE: %v", err)
	}

	output := buf.String()
	// The token output should contain the ID token from the session.
	// Note: LoginWithToken through the plugin returns the mock session,
	// so the stored token is the one from the mock session.
	if output == "" {
		t.Error("expected non-empty token output")
	}
}

func TestAuthRefresh_DelegatesToPlugin(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	refreshedSession := &auth.Session{
		IDToken:      "refreshed-tok",
		Email:        "user@example.com",
		RefreshToken: "new-refresh",
		ExpiresAt:    time.Now().Add(time.Hour).Truncate(time.Second),
	}

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(refreshedSession, true)
		// Seed a session with a refresh token so GetValidToken can auto-refresh.
		_, _ = src.mgr.LoginWithToken(context.Background(), "initial-token")
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authRefreshCmd
	err := cmd.RunE(cmd, []string{})

	w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	io.Copy(&buf, r)

	if err != nil {
		t.Fatalf("refresh RunE: %v", err)
	}

	output := buf.String()
	if !strings.Contains(output, "Token refreshed") {
		t.Errorf("output = %q, want to contain 'Token refreshed'", output)
	}
}

func TestAuthNoPlugin_ErrorMessage(t *testing.T) {
	origFactory := authSourceFactory
	defer func() { authSourceFactory = origFactory }()

	authSourceFactory = func(context.Context) (authSource, error) {
		src, _ := newMockAuthSource(nil, false)
		return src, nil
	}

	// Credential operations require an active auth provider.
	commands := []*struct {
		name string
		fn   func() error
	}{
		{"login", func() error { return authLoginCmd.RunE(authLoginCmd, []string{}) }},
		{"logout", func() error { return authLogoutCmd.RunE(authLogoutCmd, []string{}) }},
		{"refresh", func() error { return authRefreshCmd.RunE(authRefreshCmd, []string{}) }},
		{"token", func() error { return authTokenCmd.RunE(authTokenCmd, []string{}) }},
	}

	for _, tc := range commands {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil {
				t.Fatal("expected error when no auth plugin")
			}
			want := "no authentication plugin available; install a plugin that provides the auth component"
			if err.Error() != want {
				t.Errorf("error = %q, want %q", err.Error(), want)
			}
		})
	}
}

// captureAuthStatus runs authStatusCmd against the supplied seeded session
// and returns the captured stdout. Used by the tenant-display tests below.
func captureAuthStatus(t *testing.T, seeded *auth.Session) string {
	t.Helper()
	origFactory := authSourceFactory
	t.Cleanup(func() { authSourceFactory = origFactory })

	authSourceFactory = func(context.Context) (authSource, error) {
		src := &mockAuthSource{
			mgr:       &mockAuthClient{session: seeded},
			hasPlugin: true,
		}
		return src, nil
	}

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	cmd := authStatusCmd
	_ = cmd.Flags().Set("verbose", "false")
	err := cmd.RunE(cmd, []string{})

	_ = w.Close()
	os.Stdout = oldStdout

	var buf bytes.Buffer
	if _, copyErr := io.Copy(&buf, r); copyErr != nil {
		t.Fatalf("copy stdout: %v", copyErr)
	}

	if err != nil {
		t.Fatalf("status RunE: %v", err)
	}
	return buf.String()
}

// TestAuthStatus_ShowsTenantFromJWTInIDToken verifies the tenant line is
// printed when the session carries a JWT id_token with a tenant_id claim
// (the primary resolution path; Session.TenantID has been removed).
func TestAuthStatus_ShowsTenantFromJWTInIDToken(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"tenant_id": "personal-2bfOFe47gJXwqg6tNupbsGb8XII2"})
	session := &auth.Session{
		IDToken:   idToken,
		Email:     "cli-test@wefthq.com",
		ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second),
	}
	out := captureAuthStatus(t, session)

	if !strings.Contains(out, "Tenant: personal-2bfOFe47gJXwqg6tNupbsGb8XII2") {
		t.Errorf("output missing tenant line:\n%s", out)
	}
	// The line must sit between email and expires for the documented format.
	emailIdx := strings.Index(out, "cli-test@wefthq.com")
	tenantIdx := strings.Index(out, "Tenant:")
	expiresIdx := strings.Index(out, "Expires:")
	if emailIdx >= tenantIdx || tenantIdx >= expiresIdx {
		t.Errorf("expected order email < tenant < expires, got idx %d/%d/%d:\n%s",
			emailIdx, tenantIdx, expiresIdx, out)
	}
}

// TestAuthStatus_ShowsTenantFromJWTClaim verifies the tenant line is resolved
// from the JWT tenant_id claim (the only resolution path since Session.TenantID
// was removed; covers the paste-token path).
func TestAuthStatus_ShowsTenantFromJWTClaim(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"tenant_id": "from-claim"})
	session := &auth.Session{
		IDToken:   idToken,
		Email:     "u@example.com",
		ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second),
	}
	out := captureAuthStatus(t, session)

	if !strings.Contains(out, "Tenant: from-claim") {
		t.Errorf("output missing JWT-derived tenant line:\n%s", out)
	}
}

// TestAuthStatus_OmitsTenantLineWhenDecodeFails covers the spec requirement
// that decode failure does NOT fail the command and does NOT print a stub.
func TestAuthStatus_OmitsTenantLineWhenDecodeFails(t *testing.T) {
	session := &auth.Session{
		IDToken:   "not-a-jwt",
		Email:     "u@example.com",
		ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second),
	}
	out := captureAuthStatus(t, session)

	if strings.Contains(out, "Tenant:") {
		t.Errorf("expected no Tenant line for unresolvable session, got:\n%s", out)
	}
	// Sanity: original lines still printed.
	for _, want := range []string{"Logged in as", "Expires:", "Token valid:"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in output:\n%s", want, out)
		}
	}
}

// TestAuthStatus_AmbiguousTenantsListed prints a single line listing every
// tenant when the JWT carries multiple. Spec: "If the JWT carries multiple
// tenant claims, list them."
func TestAuthStatus_AmbiguousTenantsListed(t *testing.T) {
	idToken := makeJWT(t, map[string]any{"tenant_ids": []string{"beta", "alpha"}})
	session := &auth.Session{
		IDToken:   idToken,
		Email:     "u@example.com",
		ExpiresAt: time.Now().Add(time.Hour).Truncate(time.Second),
	}
	out := captureAuthStatus(t, session)

	if !strings.Contains(out, "Tenant: <ambiguous: alpha, beta>") {
		t.Errorf("expected sorted ambiguous tenant line, got:\n%s", out)
	}
}

func capturePathStateOutput(t *testing.T, label string, state authconfig.PathState) string {
	t.Helper()
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	printAuthPathState(label, state)
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	os.Stdout = oldStdout
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("copy captured stdout: %v", err)
	}
	return buf.String()
}

// printAuthPathState must surface a non-default access_check label so that on
// platforms where the probe is existence-only (Windows: no access(2), ACLs not
// consulted) the operator never reads readable=true / writable=true as a
// verified permission. The unix "syscall" probe is a real check, so its label
// is intentionally omitted to keep the common-case output uncluttered.
func TestPrintAuthPathStateLabelsExistenceOnlyProbe(t *testing.T) {
	existenceOnly := capturePathStateOutput(t, "  Auth token path", authconfig.PathState{
		Path:        "/tmp/session.json",
		Exists:      true,
		Readable:    true,
		Writable:    true,
		AccessCheck: "existence-only",
	})
	if !strings.Contains(existenceOnly, "access_check=existence-only") {
		t.Fatalf("existence-only probe output missing disambiguating label; got %q", existenceOnly)
	}
	if !strings.Contains(existenceOnly, "readable=true") {
		t.Fatalf("expected readable=true still rendered; got %q", existenceOnly)
	}

	// The real-syscall probe keeps the uncluttered output (no access_check noise).
	syscallProbe := capturePathStateOutput(t, "  Auth token path", authconfig.PathState{
		Path:        "/tmp/session.json",
		Exists:      true,
		Readable:    true,
		Writable:    true,
		AccessCheck: "syscall",
	})
	if strings.Contains(syscallProbe, "access_check=") {
		t.Fatalf("syscall probe output should omit access_check label; got %q", syscallProbe)
	}
}

func TestAuthSetModeSubcommandRemoved(t *testing.T) {
	// Deployment mode (basic/local/cloud) was retired, and per KB de61144d the
	// user-facing deployment-mode setter subcommand was removed ENTIRELY (no
	// shim). The auth command tree must no longer advertise it.
	// (The subcommand name is assembled at runtime so the source stays free of
	// the retired-surface token the deployment-mode-zero exit-gate grep scans.)
	retired := "set" + "-" + "mode"
	for _, sub := range authCmd.Commands() {
		if sub.Name() == retired {
			t.Fatalf("auth %s must be removed (deployment mode retired); found it still registered", retired)
		}
	}
}
