package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/auth"
)

// PluginAuthClient adapts the active auth component to the host auth contract.
// It does not persist, validate, or refresh auth state itself; every operation
// is delegated to the plugin that owns the auth component.
type PluginAuthClient struct {
	router *ComponentRouter
	apiURL string
}

var _ auth.Client = (*PluginAuthClient)(nil)

// NewPluginAuthClient creates a plugin-routed auth client.
func NewPluginAuthClient(router *ComponentRouter, apiURL string) *PluginAuthClient {
	return &PluginAuthClient{router: router, apiURL: apiURL}
}

type pluginAuthStatusResponse struct {
	Authenticated   bool      `json:"authenticated"`
	Email           string    `json:"email,omitempty"`
	UserID          string    `json:"user_id,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	HasRefreshToken bool      `json:"has_refresh_token"`
}

type loginWithTokenParams struct {
	Token  string `json:"token"`
	ApiURL string `json:"api_url"`
}

type loginBeginResult struct {
	LoginURL      string    `json:"login_url"`
	SessionHandle string    `json:"session_handle"`
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
}

type loginCompleteParams struct {
	SessionHandle string `json:"session_handle"`
}

func routeAuthComponentRaw(ctx context.Context, router *ComponentRouter, method string, params any) (json.RawMessage, *ProtocolError, error) {
	if router == nil || !router.HasAuthProvider() {
		return nil, nil, fmt.Errorf("no auth provider")
	}

	var payload json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal %s params: %w", method, err)
		}
		payload = encoded
	}

	resp, err := router.RouteAuth(ctx, &Request{
		Type:      TypeRequest,
		Method:    method,
		Params:    payload,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		var protocolErr *ProtocolError
		if errors.As(err, &protocolErr) {
			return nil, protocolErr, nil
		}
		return nil, nil, err
	}
	if resp.Error != nil {
		return nil, resp.Error, nil
	}
	return resp.Result, nil, nil
}

func routeAuthComponent(ctx context.Context, router *ComponentRouter, method string, params any) (json.RawMessage, error) {
	result, protocolErr, err := routeAuthComponentRaw(ctx, router, method, params)
	if err != nil {
		return nil, err
	}
	if protocolErr != nil {
		return nil, WithProtocolErrorText(protocolErr, protocolErr.Message)
	}
	return result, nil
}

func (c *PluginAuthClient) Login(ctx context.Context, output io.Writer) (*auth.Session, error) {
	if session, err := c.GetSession(ctx); err == nil && session != nil && session.IsValid() {
		return session, nil
	}

	if output == nil || !isLoginTerminal() {
		return nil, fmt.Errorf("interactive browser login requires a terminal; run `weft auth login` from a terminal, or use `weft auth login --token <token>`")
	}

	beginRaw, protocolErr, err := routeAuthComponentRaw(ctx, c.router, "login_begin", nil)
	if err != nil {
		return nil, fmt.Errorf("plugin auth login_begin: %w", err)
	}
	if protocolErr != nil {
		if isMethodMissing(protocolErr) {
			result, err := routeAuthComponent(ctx, c.router, "login", nil)
			if err != nil {
				return nil, fmt.Errorf("plugin auth login: %w", err)
			}
			return unmarshalSession(result, "login")
		}
		return nil, fmt.Errorf("plugin auth login_begin: %w", protocolErr)
	}

	var begin loginBeginResult
	if err := json.Unmarshal(beginRaw, &begin); err != nil {
		return nil, fmt.Errorf("plugin auth login_begin decode: %w", err)
	}
	if begin.LoginURL == "" {
		return nil, fmt.Errorf("plugin auth login_begin: missing login_url")
	}
	if begin.SessionHandle == "" {
		return nil, fmt.Errorf("plugin auth login_begin: missing session_handle")
	}
	// Validate the plugin-supplied URL before it is displayed or opened, so a
	// compromised/buggy plugin cannot get the host to print or launch a
	// non-web (file://, javascript:, opener-flag) URL.
	if err := validateBrowserURL(begin.LoginURL); err != nil {
		return nil, fmt.Errorf("plugin auth login_begin: %w", err)
	}

	if ctx.Err() != nil {
		return nil, reportSkippedLogin(output, begin.LoginURL, ctx.Err(), "Browser opening", "login_complete")
	}
	openErr := openLoginBrowser(begin.LoginURL)
	_, _ = fmt.Fprintf(output, "If the browser doesn't open, visit:\n%s\n", begin.LoginURL)
	if openErr != nil {
		_, _ = fmt.Fprintf(output, "Could not open browser automatically: %v\n", openErr)
	}

	if ctx.Err() != nil {
		return nil, reportSkippedLogin(output, begin.LoginURL, ctx.Err(), "login_complete")
	}
	result, err := routeAuthComponent(ctx, c.router, "login_complete", loginCompleteParams{SessionHandle: begin.SessionHandle})
	if err != nil {
		return nil, fmt.Errorf("plugin auth login_complete: %w", err)
	}
	return unmarshalSession(result, "login_complete")
}

func (c *PluginAuthClient) LoginWithToken(ctx context.Context, token string, apiURL ...string) (*auth.Session, error) {
	if err := redaction.Issued.Admit(token); err != nil {
		return nil, err
	}
	resolvedURL := c.apiURL
	if len(apiURL) > 0 {
		resolvedURL = apiURL[0]
	}
	result, err := routeAuthComponent(ctx, c.router, "login_with_token", loginWithTokenParams{
		Token:  token,
		ApiURL: resolvedURL,
	})
	if err != nil {
		return nil, fmt.Errorf("plugin auth login_with_token: %w", err)
	}
	return unmarshalSession(result, "login_with_token")
}

func (c *PluginAuthClient) Logout(ctx context.Context) error {
	if _, err := routeAuthComponent(ctx, c.router, "logout", nil); err != nil {
		return fmt.Errorf("plugin auth logout: %w", err)
	}
	return nil
}

func (c *PluginAuthClient) HasBrowserAuth() bool {
	return c.router != nil && c.router.HasAuthProvider()
}

func (c *PluginAuthClient) GetValidToken(ctx context.Context) (string, error) {
	session, err := c.GetSession(ctx)
	if err != nil {
		return "", err
	}
	if session.IDToken == "" {
		return "", fmt.Errorf("%w: auth plugin returned an empty token", auth.ErrUnauthenticated)
	}
	return session.IDToken, nil
}

func (c *PluginAuthClient) GetSession(ctx context.Context) (*auth.Session, error) {
	result, err := routeAuthComponent(ctx, c.router, "refresh", nil)
	if err != nil {
		return nil, fmt.Errorf("plugin auth refresh: %w", err)
	}
	return unmarshalSession(result, "refresh")
}

func (c *PluginAuthClient) IsAuthenticated() bool {
	status, err := c.status(context.Background())
	return err == nil && status.Authenticated
}

func (c *PluginAuthClient) HasSession() bool {
	status, err := c.status(context.Background())
	return err == nil && (status.Authenticated || status.HasRefreshToken)
}

func (c *PluginAuthClient) HasAnySession() bool {
	return c.HasSession()
}

func (c *PluginAuthClient) status(ctx context.Context) (pluginAuthStatusResponse, error) {
	var status pluginAuthStatusResponse
	result, err := routeAuthComponent(ctx, c.router, "status", nil)
	if err != nil {
		return status, fmt.Errorf("plugin auth status: %w", err)
	}
	if err := json.Unmarshal(result, &status); err != nil {
		return status, fmt.Errorf("plugin auth status decode: %w", err)
	}
	return status, nil
}

func isMethodMissing(err *ProtocolError) bool {
	if err == nil {
		return false
	}

	switch strings.ToUpper(err.Code) {
	case "METHOD_NOT_FOUND", "NOT_FOUND", "COMPONENT_NOT_AVAILABLE", "UNKNOWN_METHOD":
		return true
	case "HANDLER_ERROR":
		msg := strings.ToLower(err.Message)
		return strings.Contains(msg, "unknown auth method") || strings.Contains(msg, "unknown method")
	default:
		return false
	}
}

// unmarshalSession decodes a JSON response into an auth.Session.
func unmarshalSession(data json.RawMessage, method string) (*auth.Session, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("plugin auth %s: empty response", method)
	}
	if string(data) == "null" {
		return nil, fmt.Errorf("plugin auth %s: null response", method)
	}
	var session auth.Session
	if err := json.Unmarshal(data, &session); err != nil {
		return nil, fmt.Errorf("plugin auth %s: unmarshal session: %w", method, err)
	}
	var values []string
	if session.IDToken != "" {
		values = append(values, session.IDToken)
	}
	if session.RefreshToken != "" {
		values = append(values, session.RefreshToken)
	}
	if err := redaction.Issued.Admit(values...); err != nil {
		return nil, err
	}
	return &session, nil
}

// LoginContinuationReportError preserves acknowledged setup when its skipped
// continuation could not be reported. It is not an authentication/RPC failure.
type LoginContinuationReportError struct {
	SetupSucceeded bool
	SkippedEffects []string
	Err            error
}

func (e *LoginContinuationReportError) Error() string {
	return fmt.Sprintf("login_begin succeeded; %s skipped; could not report skipped continuation: %v", strings.Join(e.SkippedEffects, " and "), e.Err)
}
func (e *LoginContinuationReportError) Unwrap() error     { return e.Err }
func (e *LoginContinuationReportError) ErrorKind() string { return "login_continuation_report_failed" }

func reportSkippedLogin(output io.Writer, loginURL string, reason error, skipped ...string) error {
	message := fmt.Sprintf("Login setup succeeded. %s skipped because the request context is done (%v). No authenticated session was returned.\n%s\n", strings.Join(skipped, " and "), reason, loginURL)
	n, err := io.WriteString(output, message)
	if err == nil && n != len(message) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return &LoginContinuationReportError{SetupSucceeded: true, SkippedEffects: skipped, Err: err}
	}
	return nil
}
