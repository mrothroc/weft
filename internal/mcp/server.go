package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/surface"
)

// ServerInstructions is the neutral base of the compact routing table
// injected into every MCP session. It references only core-owned tools
// (docs, auth) — plugin-contributed tool names and doc topics arrive via the
// plugin manifest's bundle.metadata.server_instructions and are appended by
// composeServerInstructions.
const ServerInstructions = `Before starting work, discover available documentation:
  weft docs action=list

Then read the relevant planning and workflow docs:
  weft docs action=get topic="<topic>"

To see config scope (user vs project) before changing settings, call the MCP tool
"auth" with action=status or run "weft auth status --diagnose" in a terminal.

Capabilities (storage, gates, tools, daemon) are provided by plugins and resolved
by source precedence (project > user/installed > embedded > bundled). Check active providers and
config scope with auth action=status.`

// DocsOnlyServerInstructions is the routing table for the state-free docs-only
// MCP server. It names only the docs tool the server actually registers.
const DocsOnlyServerInstructions = `Before starting work, discover available documentation:
  weft docs action=list

Then read the relevant planning and workflow docs:
  weft docs action=get topic="<topic>"`

// composeServerInstructions appends the plugin-contributed instruction block
// (manifest bundle.metadata.server_instructions) to the neutral base. The
// plugin block is where plugin-owned tool names and doc topics live; with no
// vocabulary the base stands alone.
func composeServerInstructions(vocab *plugin.PluginVocabularyMetadata) string {
	if vocab == nil {
		return ServerInstructions
	}
	extra := strings.TrimSpace(vocab.ServerInstructions)
	if extra == "" {
		return ServerInstructions
	}
	return ServerInstructions + "\n\n" + extra
}

// coreDegradedToolNames are the MCP tools always shown in degraded mode
// (core-owned, available without any plugin). Plugin-contributed tool names
// are added via pluginruntime.RegisterDegradedToolNames.
var coreDegradedToolNames = []string{
	"status",
	"auth",
	"config",
	"daemon",
	"docs",
}

type startupDiagnostic struct {
	Code             string                   `json:"code"`
	Message          string                   `json:"message"`
	ConfigPath       string                   `json:"config_path,omitempty"`
	Issues           []config.ValidationIssue `json:"issues,omitempty"`
	SuggestedActions []string                 `json:"suggested_actions,omitempty"`
}

func startupDiagnosticFromError(startupErr error) startupDiagnostic {
	diag := startupDiagnostic{
		Code:    "startup_failed",
		Message: startupErr.Error(),
	}

	var validationErr *config.ValidationError
	if errors.As(startupErr, &validationErr) {
		diag.Code = "invalid_config"
		diag.Message = "weft could not start because the active config is invalid"
		diag.ConfigPath = validationErr.Path
		diag.Issues = validationErr.Issues
		diag.SuggestedActions = startupSuggestions(validationErr)
	}

	if len(diag.SuggestedActions) == 0 {
		diag.SuggestedActions = []string{"Fix the startup error, then reconnect the MCP server."}
	}

	return diag
}

func startupSuggestions(validationErr *config.ValidationError) []string {
	if validationErr == nil {
		return nil
	}

	suggestions := []string{
		fmt.Sprintf("Edit %s to fix the invalid setting(s), then reconnect the MCP server.", validationErr.Path),
	}
	for _, issue := range validationErr.Issues {
		if issue.Field == "process" {
			suggestions = append(suggestions, `If you want the default workflow: weft config set process software-engineering`)
			break
		}
	}
	return suggestions
}

func newStructuredStartupErrorResult(startupErr error) *gomcp.CallToolResult {
	diag := startupDiagnosticFromError(startupErr)
	text := startupErr.Error()
	if payload, err := json.Marshal(diag); err == nil {
		text = string(payload)
	}
	return &gomcp.CallToolResult{
		Content: []gomcp.Content{
			gomcp.TextContent{
				Type: "text",
				Text: text,
			},
		},
		IsError: true,
	}
}

func addDegradedTools(s *server.MCPServer, startupErr error, authTool Tool) {
	toolNames := surface.ActiveDegradedToolNames(coreDegradedToolNames)
	for _, name := range toolNames {
		if name == "auth" && authTool != nil {
			s.AddTool(authTool.Definition(), authTool.Handle)
			continue
		}

		toolName := name
		description := "Weft failed to start. Returns the startup diagnostic."
		if toolName == "status" {
			description = "Reports why weft failed to start."
		}
		s.AddTool(
			gomcp.NewTool(toolName, gomcp.WithDescription(description)),
			func(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
				return newDegradedToolResult(toolName, startupErr), nil
			},
		)
	}
}

// newDegradedToolResult returns a result that helps the caller orient and
// act rather than just reporting failure. Each tool gets contextual guidance
// so agents and hooks can continue their OODA loop instead of hitting a wall.
func newDegradedToolResult(toolName string, startupErr error) *gomcp.CallToolResult {
	// If the error has been cleared (post-login recovery happened between
	// tool registration and this call), report that.
	if startupErr == nil {
		return gomcp.NewToolResultText("weft is recovering — reconnect the MCP server to get full tool access.")
	}

	var validationErr *config.ValidationError
	if errors.As(startupErr, &validationErr) {
		return newStructuredStartupErrorResult(startupErr)
	}

	// The guidance is intentionally neutral: the host does not know any plugin's
	// entity vocabulary, so it cannot (and must not) name SDLC tools like
	// "tasks"/"releases" here. Every degraded data tool gets the same recovery
	// instruction keyed off the tool name the caller already supplied.
	var guidance string
	if strings.Contains(startupErr.Error(), "requires an active plugin providing component") {
		guidance = "Fix the missing plugin configuration, then reconnect the MCP server."
	} else {
		guidance = fmt.Sprintf("The '%s' tool requires authentication with the active provider. "+
			"Call `auth action=login` to connect, then retry.", toolName)
	}

	msg := startupErr.Error() + "\n\n" + guidance
	return &gomcp.CallToolResult{
		Content: []gomcp.Content{
			gomcp.TextContent{Type: "text", Text: msg},
		},
		IsError: true,
	}
}

// RunDocsOnly starts the MCP server with only the documentation tool. It does
// no App boot, opens no store, starts no plugin subprocess, does not enroll in
// the maintenance journal and writes nothing to disk. The caller must register
// the docs topics with the global docs registry before calling it.
func RunDocsOnly(ctx context.Context, version string, tool *DocsTool) error {
	if tool == nil {
		return errors.New("docs-only MCP server requires a docs tool")
	}
	s := server.NewMCPServer("weft", version,
		server.WithToolCapabilities(true),
		server.WithInstructions(DocsOnlyServerInstructions),
	)
	// Register the tool without the standard decorator chain: every decorator
	// calls maintenance.EnterHost, which would enroll and write the journal.
	s.AddTool(tool.Definition(), tool.Handle)
	stdio := server.NewStdioServer(s)
	return listenMCPStdio(ctx, stdio, os.Stdin, os.Stdout, mcpMaxFrameBytes)
}

// RunDegraded starts the MCP server with a single diagnostic tool that
// reports a startup error to the LLM. Used when the application fails to
// initialize (e.g., schema version mismatch) so the MCP connection stays
// alive and can explain the problem instead of silently failing to connect.
func RunDegraded(ctx context.Context, version string, startupErr error) error {
	// Seed degraded tool names and the capability gating manifest from the
	// bundled plugin manifest so that plugin-contributed tool names are
	// available in degraded mode even though the plugin subprocess has not
	// started. This makes degraded diagnostic responses consistent
	// regardless of whether the plugin is running.
	//
	// Without plugin vocabulary, degraded startup still serves the core tools.

	vocab := plugin.BundledPluginVocabulary()
	InitCapabilityGatingManifest(vocab)
	if vocab != nil {
		surface.RegisterDegradedToolNames(vocab.DegradedToolNames)
	}

	s := server.NewMCPServer("weft", version,
		server.WithToolCapabilities(true),
		server.WithInstructions(composeServerInstructions(vocab)),
	)

	addDegradedTools(s, startupErr, nil)

	slog.Warn("MCP server starting in degraded mode", "error", startupErr.Error())

	stdio := server.NewStdioServer(s)
	return listenMCPStdio(ctx, stdio, os.Stdin, os.Stdout, mcpMaxFrameBytes)
}

// OwnershipNotifier exposes a subscribe-only view of the host's plugin
// ownership change stream. The MCP server subscribes so it can refresh its
// tool catalog (and emit notifications/tools/list_changed per the MCP spec)
// when login/logout flips component ownership in-process.
//
// This interface is satisfied by *plugin.PluginManager and
// surfaced through *app.App.OnToolsChanged. The server only needs the
// subscribe-side; ownership-source code stays in the host so the server
// stays domain-neutral.
type OwnershipNotifier interface {
	OnToolsChanged(fn func()) func()
}

// RunWithCapabilities creates an MCP server using capability-based tool gating
// instead of mode-based gating. Tools are filtered based on which capabilities
// are registered in the provided registry. The registry's OnChange callback
// re-registers tools when capabilities change (e.g., after plugin activation).
//
// Deprecated for new wiring: prefer RunWithOwnershipAwareTools so the server
// also refreshes its catalog on plugin ownership flips. Existing callers keep
// working — this entry point was retained for backward compat.
func RunWithCapabilities(ctx context.Context, version string, tools []Tool, reg *capability.Registry) error {
	return runMCPServer(ctx, version, func() []Tool { return tools }, reg, nil)
}

// RunWithOwnershipAwareTools starts the MCP server with both capability-based
// tool filtering AND plugin-ownership-aware tool catalog refresh. toolSource
// is called every time the catalog needs to be recomputed (capability change,
// ownership flip), so the host can return whichever tools the current
// ownership map dictates. notifier is the host's ownership change stream;
// every time it fires, the server re-publishes its tool catalog and (per the
// MCP spec) the underlying go-mcp library emits
// notifications/tools/list_changed to the connected client.
//
// This replaces the static tool slice in RunWithCapabilities
// with a dynamic source so login/logout hot-reload
// is observable to the MCP client without a reconnect.
func RunWithOwnershipAwareTools(ctx context.Context, version string, toolSource func() []Tool, reg *capability.Registry, notifier OwnershipNotifier, supplied ...runtimepath.Inputs) error {
	return runMCPServer(ctx, version, toolSource, reg, notifier, supplied...)
}

// runMCPServer is the shared implementation behind RunWithCapabilities and
// RunWithOwnershipAwareTools. notifier may be nil — when nil, only the
// capability-change refresh path is wired (legacy behavior).
func runMCPServer(ctx context.Context, version string, toolSource func() []Tool, reg *capability.Registry, notifier OwnershipNotifier, supplied ...runtimepath.Inputs) error {
	ctx, finish, scopeErr := maintenance.StartHost(ctx, "", "session", supplied...)
	if scopeErr != nil {
		return scopeErr
	}
	defer func() {
		if err := finish(); err != nil {
			slog.Error("session cohort close failed", "error", err)
		}
	}()

	// Seed the capability gating manifest from the bundled plugin vocabulary
	// before the first tool-list or gate-check call. InitCapabilityGatingManifest
	// is idempotent (first-call-wins), so calling it here and in RunDegraded is
	// safe even when both paths execute in tests.
	vocab := plugin.BundledPluginVocabulary()
	if source, ok := notifier.(interface {
		PluginVocabulary() *plugin.PluginVocabularyMetadata
	}); ok {
		vocab = source.PluginVocabulary()
	}
	availability, _ := notifier.(interface{ HasStorageProvider() bool })
	toolSource, listFilter := absentStorageTools(toolSource, availability, vocab)
	tools := toolSource()
	needsVocabulary := false
	for _, tool := range tools {
		if pluginProvidedTool(tool) {
			needsVocabulary = true
			break
		}
	}
	if err := ValidatePluginVocabulary(vocab, needsVocabulary); err != nil {
		return err
	}
	InitCapabilityGatingManifest(vocab)

	hooks := &server.Hooks{}
	s := server.NewMCPServer("weft", version,
		server.WithToolCapabilities(true),
		server.WithInstructions(composeServerInstructions(vocab)),
		server.WithHooks(hooks),
		server.WithToolFilter(listFilter),
	)

	watcher := newStaleBinaryWatcher()

	visible := ToolsForCapabilities(tools, reg)
	registerFilteredByCapabilities(s, visible, reg, watcher)

	slog.Info("MCP tools registered (capability-based)",
		"visible", len(visible),
		"total", len(tools),
		"ownership_aware", notifier != nil,
	)

	// When capabilities change, refresh the tool list.
	unsubCaps := reg.OnChange(func() {
		refreshToolsByCapabilities(s, toolSource(), reg, watcher)
	})
	defer unsubCaps()

	// When plugin ownership flips, refresh the tool list so the
	// new owner's contributions appear in the catalog and the loser's
	// disappear. The go-mcp server.SetTools call emits
	// notifications/tools/list_changed to subscribed clients per the MCP
	// spec, so the client picks up the change without a reconnect.
	if notifier != nil {
		unsubOwn := notifier.OnToolsChanged(func() {
			refreshToolsByCapabilities(s, toolSource(), reg, watcher)
			slog.Info("MCP tool catalog refreshed after plugin ownership flip")
		})
		defer unsubOwn()
	}

	if bridge := registerTaskNotificationBridge(ctx, s, hooks, tools); bridge != nil {
		slog.Info("MCP task notifications enabled")
	}

	stdio := server.NewStdioServer(s)
	installExactIntegerCapture(hooks, stdio)
	return listenMCPStdio(ctx, stdio, os.Stdin, os.Stdout, mcpMaxFrameBytes)
}

func registerTaskNotificationBridge(ctx context.Context, s *server.MCPServer, hooks *server.Hooks, tools []Tool) *taskNotificationBridge {
	if s == nil || hooks == nil {
		return nil
	}

	for _, tool := range tools {
		daemonTool, ok := tool.(*DaemonTool)
		if !ok || daemonTool.observe.eventSubscriber == nil {
			continue
		}
		closeEventSubscriberOnDone(ctx, daemonTool.observe.eventSubscriber)

		bridge := newTaskNotificationBridge(s, daemonTool.observe.eventSubscriber, daemonTool.observe.desktopNotifier)
		hooks.AddAfterInitialize(func(ctx context.Context, _ any, _ *gomcp.InitializeRequest, _ *gomcp.InitializeResult) {
			if session := server.ClientSessionFromContext(ctx); session != nil {
				bridge.handleSessionInitialized(session)
			}
		})
		hooks.AddOnUnregisterSession(func(_ context.Context, session server.ClientSession) {
			if session != nil {
				bridge.handleSessionUnregistered(session.SessionID())
			}
		})
		go bridge.run(ctx)
		return bridge
	}

	return nil
}

// registerFilteredByCapabilities registers tools with capability-filtered action enums.
func registerFilteredByCapabilities(s *server.MCPServer, tools []Tool, reg *capability.Registry, watcher *staleBinaryWatcher) {
	counter := detectEscalationHintCounter(tools)
	snapshotter := detectWorkerLaneSnapshotter(tools)
	for _, t := range tools {
		s.AddTool(FilteredDefinitionByCapabilities(t, reg), composeToolHandlerDecorators(t, counter, snapshotter, watcher, reg))
	}
}

// refreshToolsByCapabilities re-registers tools based on current capabilities.
// Called from registry.OnChange when capabilities are added or removed.
func refreshToolsByCapabilities(s *server.MCPServer, allTools []Tool, reg *capability.Registry, watcher *staleBinaryWatcher) {
	visible := ToolsForCapabilities(allTools, reg)
	counter := detectEscalationHintCounter(visible)
	snapshotter := detectWorkerLaneSnapshotter(visible)

	serverTools := make([]server.ServerTool, len(visible))
	for i, t := range visible {
		serverTools[i] = server.ServerTool{
			Tool:    FilteredDefinitionByCapabilities(t, reg),
			Handler: composeToolHandlerDecorators(t, counter, snapshotter, watcher, reg),
		}
	}
	s.SetTools(serverTools...)

	slog.Info("MCP tools refreshed after capability change",
		"visible", len(visible),
		"total", len(allTools),
	)
}

// composeToolHandlerDecorators wires the active response decorators in the
// correct order. The stale-binary guard runs OUTERMOST so it can hard-fail
// the call before any inner decorator inspects a result that was produced by
// stale code. The worker-lane injector runs BEFORE the tool handler (it mutates
// the REQUEST so the plugin can render a host-sourced availability hint); the
// action-capability gate runs on the mutated request immediately before
// dispatch, so hidden actions cannot reach a visible tool's handler; the
// escalation-hint decorator runs AFTER the handler (it merges host-owned
// pattern_guidance into the RESPONSE). Both run only when admission allows it
// (current or explicitly disabled). The outer guard then appends freshness from
// that same admission snapshot, leaving every inner content block untouched.
// Go errors pass through unchanged and carry no added freshness envelope.
func composeToolHandlerDecorators(t Tool, counter escalationHintCounter, snapshotter workerLaneSnapshotter, watcher *staleBinaryWatcher, reg *capability.Registry) func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	base := wrapToolHandlerWithActionCapabilityGate(t, t.Handle, reg)
	withWorkerLanes := wrapToolHandlerWithWorkerLanes(t, base, snapshotter)
	withEscalation := wrapToolHandlerWithEscalationHint(t, withWorkerLanes, counter)
	decorated := wrapToolHandlerWithStaleBinaryHardFail(t, withEscalation, watcher)
	outer := func(ctx context.Context, req gomcp.CallToolRequest) (result *gomcp.CallToolResult, err error) {
		done, scopeErr := maintenance.EnterHost(ctx, "")
		if scopeErr != nil {
			return nil, scopeErr
		}
		defer func() { err = errors.Join(err, done()) }()
		return decorated(ctx, req)
	}
	if proxy, ok := t.(*PluginProxyTool); ok {
		return func(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
			result, err := outer(ctx, req)
			return stampServingPluginIdentity(result, proxy.servingIdentity), err
		}
	}
	return outer
}

func wrapToolHandlerWithActionCapabilityGate(t Tool, next func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error), reg *capability.Registry) func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	if reg == nil {
		reg = capability.New()
	}
	return func(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		action, _ := req.Params.Arguments["action"].(string)
		if action == "" {
			return next(ctx, req)
		}
		if err := CheckGateWithRegistry(t, action, reg); err != nil {
			var protocol *plugin.ProtocolError
			if errors.As(err, &protocol) {
				return protocolErrorResult(protocol.Code, protocol.Message, protocol.Details), nil
			}
			return gomcp.NewToolResultError(err.Error()), nil
		}
		return next(ctx, req)
	}
}
