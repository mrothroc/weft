package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/core/auth"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
)

type pluginLoginRequest struct {
	Token  string `json:"token,omitempty"`
	ApiURL string `json:"api_url,omitempty"`
}

const nonInteractiveLoginMessage = "interactive browser login is not available from MCP stdio. Run `weft auth login` from a terminal, or call `auth action=login` with the `token` parameter."

// AuthTool implements the Tool interface for authentication operations.
// When an auth plugin is active, auth actions delegate to the plugin auth
// component. Without an active auth provider, auth operations are not configured.
type AuthTool struct {
	client  auth.Client
	apiURL  string       // resolved API URL (env -> config fallback)
	onLogin func() error // optional callback to refresh server state after login succeeds

	// configMode is a human-readable label seed for the status surface. The
	// deployment-mode concept (basic/local/cloud) was retired, so this is now
	// effectively always empty; activeModeLabel derives the live label from
	// capability state instead.
	configMode string

	configScope config.Scope // "user" or "project"
	configPath  string       // absolute path to active config file
	projectRoot string       // resolved project root when config scope is project

	componentRouter *plugin.ComponentRouter
	pluginMgr       *plugin.PluginManager // optional; enables progressive activation on login

	capReg *capability.Registry // optional; capability registry for mode-free gating

	// provenanceReporter, when set, enriches the status response with the
	// work-session provenance view (active sessions + primer status
	// + policy owner + next action). nil = no enrichment (legacy
	// behavior; status output omits the provenance fields). The reporter
	// is invoked with t.projectRoot so the scope matches the operator's
	// current project.
	provenanceReporter provenance.ProvenanceReporter
}

// NewAuthTool creates a new AuthTool.
// apiURL is the resolved API URL (from env or config).
// resolved provides config values and scope metadata (may be nil for tests).
func NewAuthTool(client auth.Client, apiURL string, resolved *config.ResolvedConfig) *AuthTool {
	t := &AuthTool{client: client, apiURL: apiURL}
	if resolved != nil {
		t.configMode = resolved.Mode
		t.configScope = resolved.Scope
		t.configPath = resolved.ConfigPath
		t.projectRoot = resolved.ProjectRoot
	}
	return t
}

// SetPluginManager sets the plugin manager for progressive component activation.
// This is called during server setup after both the AuthTool and PluginManager
// are created. The PluginManager enables login to activate cloud plugin
// components and logout to deactivate them.
func (t *AuthTool) SetPluginManager(pm *plugin.PluginManager) {
	t.pluginMgr = pm
}

// SetComponentRouter sets the component router used to delegate auth status
// to an active plugin auth component when available.
func (t *AuthTool) SetComponentRouter(router *plugin.ComponentRouter) {
	t.componentRouter = router
}

// SetCapabilityRegistry sets the capability registry so that login/logout
// can register and unregister cloud capabilities directly instead of going
// through the mode package.
func (t *AuthTool) SetCapabilityRegistry(reg *capability.Registry) {
	t.capReg = reg
}

// SetOnLoginSuccess registers a callback invoked after a successful login.
// It is used by degraded MCP startup to swap placeholder tool handlers for
// the live application without requiring a reconnect.
func (t *AuthTool) SetOnLoginSuccess(fn func() error) {
	t.onLogin = fn
}

// SetProvenanceReporter wires the work-session provenance reporter.
// When set, AuthTool.handleStatus enriches its JSON response with:
//
//   - "provenance": []provenance.ProvenanceStatus rows (one per active session, or a
//     single synthetic no_active_session row)
//   - "primer_status": top-level mirror of the row's primer_status when
//     exactly one active session exists (quick-scan convenience)
//   - "policy_owner": top-level mirror of the reporter's PolicyOwner()
//   - "provenance_error": sanitized error string when the reporter fails
//     (non-fatal; the status payload otherwise renders normally)
//   - "diagnostics.provenance": same rows surfaced inside the verbose
//     diagnostics block (one reporter call per status invocation; not
//     double-fetched)
//
// nil = no enrichment (legacy behavior preserved).
func (t *AuthTool) SetProvenanceReporter(r provenance.ProvenanceReporter) {
	t.provenanceReporter = r
}

// activeModeLabel returns a human-readable mode label derived from capability state.
// configMode is the static config mode ("basic", "local", "cloud"); when "cloud",
// the mode never falls back — it is always "cloud" regardless of capability state.
func activeModeLabel(reg *capability.Registry, configMode string) string {
	// Cloud mode never falls back (data lives in BigQuery; local mode can't reach it).
	if configMode == "cloud" {
		return "cloud"
	}
	if reg == nil {
		return "local"
	}
	if reg.Has("storage:cloud") {
		return "cloud"
	}
	if reg.Sovereignty() == "CLOUD" {
		return "authenticated"
	}
	return "local"
}

// Definition returns the MCP tool schema for the auth tool.
func (t *AuthTool) Definition() gomcp.Tool {
	return gomcp.NewTool("auth",
		gomcp.WithDescription("Manage authentication (login, logout, status, refresh)."),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Operation to perform"),
			gomcp.Enum("login", "logout", "status", "refresh"),
		),
		gomcp.WithString("token",
			gomcp.Description("Auth token for non-interactive login. Browser login is not available over MCP stdio; run `weft auth login` from a terminal for browser login."),
		),
		gomcp.WithBoolean("force",
			gomcp.Description("Force re-authentication even if already logged in"),
		),
		gomcp.WithBoolean("verbose",
			gomcp.Description("Include auth path and permission diagnostics without token contents"),
		),
	)
}

// Handle dispatches a CallToolRequest to the appropriate handler based on
// the "action" parameter.
func (t *AuthTool) Handle(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	action, _ := req.Params.Arguments["action"].(string)

	switch action {
	case "login":
		return t.handleLogin(ctx, req)
	case "logout":
		return t.handleLogout(ctx)
	case "status":
		return t.handleStatus(ctx, req)
	case "refresh":
		return t.handleRefresh(ctx)
	default:
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q", action)), nil
	}
}

func (t *AuthTool) handleLogin(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	token, _ := req.Params.Arguments["token"].(string)
	force, _ := req.Params.Arguments["force"].(bool)

	if t.componentRouter != nil && t.componentRouter.HasAuthProvider() {
		if token == "" {
			return gomcp.NewToolResultError(nonInteractiveLoginMessage), nil
		}
		if force {
			if err := t.pluginLogout(ctx); err != nil {
				return gomcp.NewToolResultError(fmt.Sprintf("force logout failed: %v", err)), nil
			}
		}

		session, err := t.pluginLogin(ctx, token)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("login failed: %v", err)), nil
		}

		if token != "" && session.Email == "" {
			session.Email = "(opaque token)"
		}

		return t.loginSuccessResult(ctx, session, "", token == ""), nil
	}

	if t.client != nil {
		if token == "" {
			return gomcp.NewToolResultError(nonInteractiveLoginMessage), nil
		}
		if force {
			if err := t.client.Logout(ctx); err != nil {
				return gomcp.NewToolResultError(fmt.Sprintf("force logout failed: %v", err)), nil
			}
		}

		var (
			session *auth.Session
			err     error
		)
		if token != "" {
			session, err = t.client.LoginWithToken(ctx, token, t.apiURL)
		} else {
			session, err = t.client.Login(ctx, nil)
		}
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("login failed: %v", err)), nil
		}

		if token != "" && session.Email == "" {
			session.Email = "(opaque token)"
		}

		return t.loginSuccessResult(ctx, session, "", token == ""), nil
	}

	return gomcp.NewToolResultError("auth not configured: no auth provider is active"), nil
}

// loginSuccessResult builds the success response after a completed browser login,
// including dynamic mode upgrade and progressive plugin component activation
// driven by the ownership reconciler.
func (t *AuthTool) loginSuccessResult(ctx context.Context, session *auth.Session, activationSummary string, includeTenant bool) *gomcp.CallToolResult {
	// includeTenant was previously used to include session.TenantID in the
	// message. Session.TenantID has been removed; tenant info is now resolved
	// from JWT claims by the cloud plugin. Preserve the original casing for
	// API compatibility: includeTenant=false uses lowercase "logged in as".
	output := fmt.Sprintf("logged in as %s", session.Email)
	if includeTenant {
		output = fmt.Sprintf("Logged in as %s", session.Email)
	}

	if activationSummary != "" {
		output += activationSummary
	}

	// Hot-reload: onLogin re-registers capabilities for owned components and
	// refreshes the MCP tool catalog so newly-authenticated cloud surfaces
	// become visible without a reconnect. Component ownership itself is
	// resolved by source precedence and does not depend on auth state.
	if ctx.Err() != nil {
		output += "\n\nLogin succeeded, but MCP tool refresh was skipped because the request context is done. Tool availability was not refreshed."
		return gomcp.NewToolResultText(output)
	}
	if t.onLogin != nil {
		if err := t.onLogin(); err != nil {
			output += fmt.Sprintf("\n\nLogin succeeded, but MCP tool refresh failed: %v\nReconnect the MCP server if other tools still return the startup error.", err)
			return gomcp.NewToolResultText(output)
		}
	}

	output += "\n\nNew tools are now available."
	return gomcp.NewToolResultText(output)
}

func (t *AuthTool) handleLogout(ctx context.Context) (*gomcp.CallToolResult, error) {
	if t.componentRouter != nil && t.componentRouter.HasAuthProvider() {
		if err := t.pluginLogout(ctx); err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("logout failed: %v", err)), nil
		}
		return gomcp.NewToolResultText("logged out"), nil
	}

	if t.client != nil {
		if err := t.client.Logout(ctx); err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("logout failed: %v", err)), nil
		}
		return gomcp.NewToolResultText("logged out"), nil
	}

	return gomcp.NewToolResultError("auth not configured: no auth provider is active"), nil
}

// scopeNote returns a human-readable explanation of what the active config scope means.
func (t *AuthTool) scopeNote() string {
	if t.configScope == config.ScopeProject {
		return "Using project config. Changes only affect this project."
	}
	return "Using user-level config (no project detected). Changes affect all projects without their own .weft/config.json."
}

type pluginStatusResponse struct {
	Authenticated   bool      `json:"authenticated"`
	Email           string    `json:"email,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitempty"`
	HasRefreshToken bool      `json:"has_refresh_token"`
}

func (t *AuthTool) baseStatus() map[string]any {
	base := map[string]any{
		"config_mode":  t.configMode,
		"active_mode":  activeModeLabel(t.capReg, t.configMode),
		"config_scope": string(t.configScope),
		"config_path":  t.configPath,
		"scope_note":   t.scopeNote(),
	}

	if t.capReg != nil {
		base["sovereignty"] = t.capReg.Sovereignty()
		caps := t.capReg.AllProviders()
		capList := make([]map[string]string, len(caps))
		for i, c := range caps {
			capList[i] = map[string]string{
				"name":     c.Name,
				"category": c.Category,
				"trust":    c.Trust.String(),
				"source":   c.Source,
				"label":    c.Label,
			}
		}
		base["capabilities"] = capList
	}

	return base
}

// applyProvenanceFields enriches the status map with the provenance
// view. Called once per handleStatus invocation (avoid double-fetching for
// the verbose-diagnostics surface).
//
// Contract:
//   - reporter nil -> no fields added (back-compat).
//   - reporter error -> "provenance_error" field with the sanitized
//     message; base status still renders. NEVER fail the status response.
//   - reporter returns rows -> "provenance" array always present. When
//     exactly one row, mirror its primer_status to top-level
//     "primer_status" for quick-scan. "policy_owner" mirrored from
//     reporter (safe for any row count).
//
// Returns the rows (or nil on error) so the verbose-diagnostics branch
// can reuse them without re-invoking the reporter.
func (t *AuthTool) applyProvenanceFields(ctx context.Context, base map[string]any) []provenance.ProvenanceStatus {
	if t.provenanceReporter == nil {
		return nil
	}
	rows, err := t.provenanceReporter.ActiveProvenance(ctx, t.projectRoot)
	if err != nil {
		// Non-fatal: surface as a dedicated field so operators see the
		// failure without losing the rest of the status payload. Mode
		// downgrades, capabilities, etc. remain visible.
		base["provenance_error"] = err.Error()
		slog.Warn("provenance reporter failed", "error", err)
		// Still mirror policy_owner so the operator can see WHICH plugin's
		// reporter failed.
		if owner := t.provenanceReporter.PolicyOwner(); owner != "" {
			base["policy_owner"] = owner
		}
		return nil
	}
	base["provenance"] = rows
	if owner := t.provenanceReporter.PolicyOwner(); owner != "" {
		base["policy_owner"] = owner
	}
	// Top-level mirror only when single active session — multiple rows
	// make the mirror ambiguous (which row's status wins?). Operators with
	// >1 active session must read the array.
	if len(rows) == 1 {
		base["primer_status"] = rows[0].PrimerStatus
	}
	return rows
}

func applyStatusFields(base map[string]any, loggedIn bool, email string, expiresAt time.Time, authMethod string, tokenValid bool) {
	base["logged_in"] = loggedIn
	base["configured"] = true
	if !loggedIn {
		return
	}

	base["email"] = email
	base["token_valid"] = tokenValid
	base["auth_method"] = authMethod

	if !expiresAt.IsZero() {
		// timefmt-format-allow: MCP tool-result payload field, not a SQLite column
		base["expires_at"] = expiresAt.Format(time.RFC3339)
	}
}

func (t *AuthTool) handleStatus(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	verbose, _ := req.Params.Arguments["verbose"].(bool)
	status, err := t.Status(ctx, verbose)
	if err != nil {
		return gomcp.NewToolResultError(err.Error()), nil
	}
	return JsonResult(status)
}

// Status returns the host authentication diagnostic for CLI and MCP callers.
func (t *AuthTool) Status(ctx context.Context, verbose bool) (map[string]any, error) {
	base := t.baseStatus()
	// Enrich with provenance BEFORE building diagnostics so the verbose
	// branch can reuse the already-fetched rows (one reporter call per
	// status invocation; see TestAuthTool_Status_ReporterCalledOnceEvenWithVerbose).
	provRows := t.applyProvenanceFields(ctx, base)
	if verbose {
		base["diagnostics"] = t.authDiagnosticsWith(provRows)
	}

	if t.componentRouter != nil && t.componentRouter.HasAuthProvider() {
		resp, err := t.pluginAuthRequest(ctx, "status", nil)
		if err != nil {
			return nil, fmt.Errorf("plugin auth status failed: %w", err)
		}
		var status pluginStatusResponse
		if err := json.Unmarshal(resp, &status); err != nil {
			return nil, fmt.Errorf("plugin auth status decode failed: %w", err)
		}

		authMethod := "token"
		if status.HasRefreshToken {
			authMethod = "browser"
		}
		applyStatusFields(base, status.Authenticated, status.Email, status.ExpiresAt, authMethod, status.Authenticated)
		return base, nil
	}

	if t.client != nil {
		base["configured"] = true
		session, err := t.client.GetSession(ctx)
		if err != nil {
			base["logged_in"] = false
			return base, nil
		}

		authMethod := "token"
		if session.RefreshToken != "" {
			authMethod = "browser"
		}
		applyStatusFields(base, true, session.Email, session.ExpiresAt, authMethod, session.IsValid())
		return base, nil
	}

	base["logged_in"] = false
	base["configured"] = false
	return base, nil
}

// authDiagnosticsWith builds the diagnostics record and overlays the
// provided provenance rows (when non-nil) so the verbose status surface
// reflects the work-session view. Passing nil yields the legacy
// diagnostics shape (callers without provenance wiring or when the
// reporter errored).
func (t *AuthTool) authDiagnosticsWith(provRows []provenance.ProvenanceStatus) authconfig.Diagnostics {
	diag := authconfig.BuildDiagnostics(t.projectRoot, &config.ResolvedConfig{
		Mode:        t.configMode,
		Scope:       t.configScope,
		ConfigPath:  t.configPath,
		ProjectRoot: t.projectRoot,
	})
	if len(provRows) > 0 {
		records := make([]authconfig.ProvenanceRecord, len(provRows))
		for i, r := range provRows {
			records[i] = authconfig.ProvenanceRecord{
				ActiveSessionID:    r.ActiveSessionID,
				TaskID:             r.TaskID,
				ReleaseID:          r.ReleaseID,
				AgentID:            r.AgentID,
				BaselineSHA:        r.BaselineSHA,
				StartedAt:          r.StartedAt,
				PrimerStatus:       r.PrimerStatus,
				PrimerStatusDetail: r.PrimerStatusDetail,
				PolicyOwner:        r.PolicyOwner,
				NextAction:         r.NextAction,
			}
		}
		diag = diag.WithProvenance(records)
	}
	return diag
}

func (t *AuthTool) handleRefresh(ctx context.Context) (*gomcp.CallToolResult, error) {
	if t.componentRouter != nil && t.componentRouter.HasAuthProvider() {
		session, err := t.pluginRefresh(ctx)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("refresh failed: %v. Call auth action=login to authenticate.", err)), nil
		}
		// timefmt-format-allow: human-readable MCP tool-result text, not a SQLite column
		return gomcp.NewToolResultText(fmt.Sprintf("token refreshed, valid until %s", session.ExpiresAt.Format(time.RFC3339))), nil
	}

	if t.client != nil {
		session, err := t.client.GetSession(ctx)
		if err != nil {
			return gomcp.NewToolResultError(fmt.Sprintf("refresh failed: %v. Call auth action=login to authenticate.", err)), nil
		}
		// timefmt-format-allow: human-readable MCP tool-result text, not a SQLite column
		return gomcp.NewToolResultText(fmt.Sprintf("token refreshed, valid until %s", session.ExpiresAt.Format(time.RFC3339))), nil
	}

	return gomcp.NewToolResultError("auth not configured: no auth provider is active"), nil
}

func (t *AuthTool) pluginLogin(ctx context.Context, token string) (*auth.Session, error) {
	var params any
	if token != "" || t.apiURL != "" {
		params = pluginLoginRequest{
			Token:  token,
			ApiURL: t.apiURL,
		}
	}

	resp, err := t.pluginAuthRequest(ctx, "login", params)
	if err != nil {
		return nil, fmt.Errorf("plugin auth login: %w", err)
	}

	var session auth.Session
	if err := json.Unmarshal(resp, &session); err != nil {
		return nil, fmt.Errorf("plugin auth login decode failed: %w", err)
	}
	return &session, nil
}

func (t *AuthTool) pluginLogout(ctx context.Context) error {
	_, err := t.pluginAuthRequest(ctx, "logout", nil)
	if err != nil {
		return fmt.Errorf("plugin auth logout: %w", err)
	}
	return nil
}

func (t *AuthTool) pluginRefresh(ctx context.Context) (*auth.Session, error) {
	resp, err := t.pluginAuthRequest(ctx, "refresh", nil)
	if err != nil {
		return nil, fmt.Errorf("plugin auth refresh: %w", err)
	}

	var session auth.Session
	if err := json.Unmarshal(resp, &session); err != nil {
		return nil, fmt.Errorf("plugin auth refresh decode failed: %w", err)
	}
	return &session, nil
}

func (t *AuthTool) pluginAuthRequest(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if t.componentRouter == nil || !t.componentRouter.HasAuthProvider() {
		return nil, fmt.Errorf("no auth provider")
	}

	var payload json.RawMessage
	if params != nil {
		encoded, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("marshal %s params: %w", method, err)
		}
		payload = encoded
	}

	resp, err := t.componentRouter.RouteAuth(ctx, &plugin.Request{
		Type:      plugin.TypeRequest,
		Method:    method,
		Params:    payload,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, plugin.WithProtocolErrorText(resp.Error, resp.Error.Message)
	}
	return resp.Result, nil
}
