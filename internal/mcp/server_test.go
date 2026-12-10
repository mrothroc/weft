package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/taskevents"
)

func TestRun_IncludesServerInstructions(t *testing.T) {
	if ServerInstructions == "" {
		t.Error("ServerInstructions must not be empty")
	}
	if !strings.Contains(ServerInstructions, "docs") {
		t.Error("ServerInstructions must reference the docs tool")
	}
	if !strings.Contains(ServerInstructions, "auth action=status") {
		t.Error("ServerInstructions must name the MCP auth status action")
	}
	if !strings.Contains(ServerInstructions, "auth status --diagnose") {
		t.Error("ServerInstructions must give the terminal auth status command for config scope")
	}
}

// TestServerInstructions_NoPluginToolNames pins the neutrality contract: the
// host's base instructions may reference only core-owned tools (docs, auth).
// Plugin-contributed tool names and doc topics arrive via the manifest's
// bundle.metadata.server_instructions and are appended by
// composeServerInstructions.
func TestServerInstructions_NoPluginToolNames(t *testing.T) {
	pluginVocabulary := []string{
		"knowledge", "tasks", "projects", "releases", "epics",
		"journeys", "designs", "agent-supervision",
	}
	for _, word := range pluginVocabulary {
		if strings.Contains(ServerInstructions, word) {
			t.Errorf("base ServerInstructions must not contain plugin vocabulary %q", word)
		}
	}
}

func TestComposeServerInstructions(t *testing.T) {
	t.Run("nil vocab returns base", func(t *testing.T) {
		if got := composeServerInstructions(nil); got != ServerInstructions {
			t.Errorf("composeServerInstructions(nil) = %q, want base", got)
		}
	})

	t.Run("empty server_instructions returns base", func(t *testing.T) {
		vocab := &plugin.PluginVocabularyMetadata{ServerInstructions: "  \n "}
		if got := composeServerInstructions(vocab); got != ServerInstructions {
			t.Errorf("composeServerInstructions(empty) = %q, want base", got)
		}
	})

	t.Run("plugin block appended after base", func(t *testing.T) {
		vocab := &plugin.PluginVocabularyMetadata{
			ServerInstructions: "Search prior decisions:\n  weft knowledge action=search query=\"<the ambiguity>\"\n",
		}
		got := composeServerInstructions(vocab)
		if !strings.HasPrefix(got, ServerInstructions+"\n\n") {
			t.Fatalf("composed instructions must start with the base + blank line, got %q", got)
		}
		if !strings.Contains(got, "weft knowledge action=search") {
			t.Fatalf("composed instructions must contain the plugin block, got %q", got)
		}
	})
}

func TestRun_FiltersToolsByCapabilities(t *testing.T) {
	allTools := []Tool{
		mockTool{name: "projects"},
		mockTool{name: "auth"},
		mockTool{name: "code"},
		mockTool{name: "knowledge"},
	}

	// Empty registry (Mode 1 equivalent): only code should be hidden — all
	// code.* actions require review:code. projects, auth, and knowledge are
	// always-available (knowledge is local plugin-backed).
	reg := capability.New()

	visible := ToolsForCapabilities(allTools, reg)
	if len(visible) != 3 {
		names := make([]string, len(visible))
		for i, tool := range visible {
			names[i] = tool.Definition().Name
		}
		t.Errorf("empty registry: got %d tools %v, want 3 (projects, auth, knowledge)", len(visible), names)
	}
}

func TestRegisterTaskNotificationBridge_InitializeHookDeliversTerminalEvent(t *testing.T) {
	subscriber := newNotificationTestSubscriber()
	daemonTool := NewDaemonToolWithDeps(nil, DaemonToolDeps{
		EventSubscriber: subscriber,
	})

	hooks := &server.Hooks{}
	srv := server.NewMCPServer("weft", "test", server.WithHooks(hooks))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bridge := registerTaskNotificationBridge(ctx, srv, hooks, []Tool{daemonTool})
	if bridge == nil {
		t.Fatal("expected notification bridge")
	}
	if len(hooks.OnAfterInitialize) != 1 {
		t.Fatalf("after initialize hooks = %d, want 1", len(hooks.OnAfterInitialize))
	}
	if len(hooks.OnUnregisterSession) != 1 {
		t.Fatalf("unregister session hooks = %d, want 1", len(hooks.OnUnregisterSession))
	}

	session := newNotificationTestSession("session-bridge")
	if err := srv.RegisterSession(context.Background(), session); err != nil {
		t.Fatalf("register session: %v", err)
	}
	defer srv.UnregisterSession(context.Background(), session.SessionID())

	session.Initialize()
	hookCtx := srv.WithContext(context.Background(), session)
	hooks.OnAfterInitialize[0](hookCtx, "init-1", &gomcp.InitializeRequest{}, &gomcp.InitializeResult{})

	payload, err := json.Marshal(map[string]any{
		"status":   "completed",
		"summary":  "worker finished without polling",
		"duration": "12s",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	subscriber.events <- taskevents.Event{
		TaskID:  "task-passive",
		Type:    taskevents.TaskEventCompleted,
		Payload: payload,
	}

	select {
	case notification := <-session.ch:
		if notification.Method != taskEventNotificationMethod {
			t.Fatalf("method = %q, want %q", notification.Method, taskEventNotificationMethod)
		}
		if got := notification.Params.AdditionalFields["task_id"]; got != "task-passive" {
			t.Fatalf("task_id = %v, want task-passive", got)
		}
		if got := notification.Params.AdditionalFields["status"]; got != "completed" {
			t.Fatalf("status = %v, want completed", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notification")
	}

	hooks.OnUnregisterSession[0](context.Background(), session)
	if got := len(bridge.sessionIDs()); got != 0 {
		t.Fatalf("active sessions = %d, want 0", got)
	}
}

type staticTextTool struct {
	name string
	text string
}

func (t staticTextTool) Definition() gomcp.Tool {
	return gomcp.NewTool(t.name)
}

func (t staticTextTool) Handle(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return gomcp.NewToolResultText(t.text), nil
}

type fakeEscalationCounter struct {
	count int
}

func (f fakeEscalationCounter) CountPendingEscalations(context.Context) (int, error) {
	return f.count, nil
}

type counterAwareTool struct {
	name    string
	payload string
	counter escalation.PendingCountProvider
}

func (t counterAwareTool) Definition() gomcp.Tool {
	return gomcp.NewTool(t.name)
}

func (t counterAwareTool) Handle(_ context.Context, _ gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return gomcp.NewToolResultText(t.payload), nil
}

func (t counterAwareTool) EscalationHintCounter() escalationHintCounter {
	counter, _ := t.counter.(escalationHintCounter)
	return counter
}

func TestRegister_AddsEscalationHintToJSONResponses(t *testing.T) {
	counterTool := counterAwareTool{
		name:    "counter",
		payload: `{"ok":true}`,
		counter: fakeEscalationCounter{count: 2},
	}
	plainTool := staticTextTool{name: "plain", text: `{"status":"ok"}`}
	handler := wrapToolHandlerWithEscalationHint(plainTool, plainTool.Handle, detectEscalationHintCounter([]Tool{counterTool, plainTool}))

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	var payload struct {
		Status   string          `json:"status"`
		Guidance PatternGuidance `json:"pattern_guidance"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal decorated result: %v", err)
	}
	if payload.Status != "ok" {
		t.Fatalf("status = %q, want ok", payload.Status)
	}
	if payload.Guidance.Guidance != "ATTENTION: 2 escalation(s) pending human decision. Run worker action=escalations." {
		t.Fatalf("guidance = %q", payload.Guidance.Guidance)
	}
	if len(payload.Guidance.RequiredActions) != 1 || payload.Guidance.RequiredActions[0].Command != "worker action=escalations" {
		t.Fatalf("required actions = %+v", payload.Guidance.RequiredActions)
	}
}

func TestRegister_AppendsEscalationHintToExistingGuidance(t *testing.T) {
	counterTool := counterAwareTool{
		name:    "counter",
		payload: `{"ok":true}`,
		counter: fakeEscalationCounter{count: 1},
	}
	guidedTool := staticTextTool{name: "guided", text: `{"status":"ok","pattern_guidance":{"next_step_required":false,"step_number":1,"total_steps":1,"required_actions":[{"command":"tasks action=claim","description":"Claim work"}],"guidance":"Existing guidance"}}`}
	handler := wrapToolHandlerWithEscalationHint(guidedTool, guidedTool.Handle, detectEscalationHintCounter([]Tool{counterTool, guidedTool}))

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	var payload struct {
		Guidance PatternGuidance `json:"pattern_guidance"`
	}
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("unmarshal decorated result: %v", err)
	}
	if !strings.Contains(payload.Guidance.Guidance, "Existing guidance") {
		t.Fatalf("expected existing guidance to remain, got %q", payload.Guidance.Guidance)
	}
	if !strings.Contains(payload.Guidance.Guidance, "ATTENTION: 1 escalation(s) pending human decision. Run worker action=escalations.") {
		t.Fatalf("expected escalation hint to be appended, got %q", payload.Guidance.Guidance)
	}
	if payload.Guidance.TotalSteps != 2 {
		t.Fatalf("total steps = %d, want 2", payload.Guidance.TotalSteps)
	}
	if payload.Guidance.RequiredActions[1].Command != "worker action=escalations" {
		t.Fatalf("second required action = %+v", payload.Guidance.RequiredActions[1])
	}
}

func TestRegister_SkipsEscalationHintWhenCountIsZero(t *testing.T) {
	counterTool := counterAwareTool{
		name:    "counter",
		payload: `{"ok":true}`,
		counter: fakeEscalationCounter{count: 0},
	}
	plainTool := staticTextTool{name: "plain", text: `{"status":"ok"}`}
	handler := wrapToolHandlerWithEscalationHint(plainTool, plainTool.Handle, detectEscalationHintCounter([]Tool{counterTool, plainTool}))

	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}

	text := result.Content[0].(gomcp.TextContent).Text
	if strings.Contains(text, "pattern_guidance") {
		t.Fatalf("expected no pattern_guidance when escalation count is zero, got %s", text)
	}
}

type escalationCountSpy struct{ calls int }

func (s *escalationCountSpy) CountPendingEscalations(context.Context) (int, error) {
	s.calls++
	return 1, nil
}

func TestWorkerEscalationsNoHintRead(t *testing.T) {
	tool := NewWorkerTool()
	counter := &escalationCountSpy{}
	// Drive the decoration boundary with a populated response independently of
	// provider availability and the response's own pending-list read.
	next := func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		return JsonResult(map[string]int{"count": 1})
	}
	handler := wrapToolHandlerWithEscalationHint(tool, next, counter)
	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"action": "escalations"}
	result, err := handler(t.Context(), req)
	if err != nil || result.IsError {
		t.Fatalf("worker escalations failed: %+v, %v", result, err)
	}
	if counter.calls != 0 {
		t.Fatalf("worker escalations decorator read the inbox %d times", counter.calls)
	}
}
