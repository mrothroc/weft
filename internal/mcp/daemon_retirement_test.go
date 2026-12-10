package mcp

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

var observationRetirements = []struct {
	name, action, taskID, message string
}{
	{"workers", "workers", "", "daemon action=workers is retired. Use worker action=list view=execution for the worker inventory and configured executors."},
	{"liveness", "worker_liveness", "", "daemon action=worker_liveness is retired. Use worker action=liveness."},
	{"registry status", "status", "", "daemon action=status is retired. For task status, use tasks action=get or weft tasks watch <task-id> with a remote daemon provider. Use --snapshot for a single execution status report. For the executor registry, use worker action=list view=registry."},
	{"task status", "status", "task-fixture", "daemon action=status is retired. For task status, use tasks action=get or weft tasks watch <task-id> with a remote daemon provider. Use --snapshot for a single execution status report. For the executor registry, use worker action=list view=registry."},
}

type observationCounter struct{ calls int }

func (c *observationCounter) CountPendingEscalations(context.Context) (int, error) {
	c.calls++
	return 1, nil
}

func TestDaemonObservationRetirements(t *testing.T) {
	t.Setenv(EnvDisableStalenessCheck, "1")
	for _, row := range observationRetirements {
		t.Run(row.name, func(t *testing.T) {
			tool := NewDaemonTool(nil)
			result, err := composeToolHandlerDecorators(tool, nil, nil, nil, capability.New())(t.Context(), observationRequest(row.action, row.taskID))
			if err != nil || result == nil || !result.IsError {
				t.Fatalf("expected typed refusal, got %+v / %v", result, err)
			}
			assertFreshness(t, result, "disabled")
			raw, _ := resultText(result)
			var refusal plugin.ProtocolError
			if err := json.Unmarshal([]byte(raw), &refusal); err != nil {
				t.Fatalf("decode refusal %q: %v", raw, err)
			}
			want := map[string]any{"error_kind": "action_retired", "tool": "daemon", "action": row.action}
			if refusal.Code != "FAILED_PRECONDITION" || refusal.Message != row.message || !reflect.DeepEqual(refusal.Details, want) {
				t.Fatalf("refusal = %+v, want message %q and details %v", refusal, row.message, want)
			}
		})
	}
}

func TestDaemonObservationRefusalBeforeRead(t *testing.T) {
	t.Setenv(EnvDisableStalenessCheck, "1")
	for _, row := range observationRetirements {
		t.Run(row.name, func(t *testing.T) {
			count := &observationCounter{}
			bindingCalls := 0
			tool := NewDaemonToolWithDeps(nil, DaemonToolDeps{ValidateBindings: func(string) error {
				bindingCalls++
				return &plugin.DaemonBindingsChangedError{Surface: "fixture", Reason: "owner changed"}
			}})
			handler := composeToolHandlerDecorators(tool, count, nil, nil, capability.New())
			if _, err := handler(t.Context(), observationRequest(row.action, row.taskID)); err != nil {
				t.Fatal(err)
			}
			if bindingCalls != 0 || count.calls != 0 {
				t.Fatalf("retired action consulted binding %d times and inbox %d times", bindingCalls, count.calls)
			}
			tool.SetNoProjectStore(&plugin.ProtocolError{Code: "NO_PROJECT", Message: "no project fixture"})
			result, err := handler(t.Context(), observationRequest(row.action, row.taskID))
			raw, _ := resultText(result)
			if err != nil || !strings.Contains(raw, "action_retired") {
				t.Fatalf("projectless response = %q, %v", raw, err)
			}
			if _, err := handler(t.Context(), callToolRequest("daemon", "run")); err != nil || count.calls != 1 {
				t.Fatalf("positive counter control called %d times, err = %v", count.calls, err)
			}
		})
	}
}

func observationRequest(action, taskID string) gomcp.CallToolRequest {
	req := callToolRequest("daemon", action)
	if taskID != "" {
		req.Params.Arguments["task_id"] = taskID
	}
	return req
}

func TestObservationActionSchemas(t *testing.T) {
	if entry, ok := coreGatingManifest["worker.escalations"]; !ok || entry != capLocal {
		t.Errorf("worker escalations core gating = %+v, present=%t, want capLocal", entry, ok)
	}
	s := server.NewMCPServer("fixture", "test")
	registerFilteredByCapabilities(s, []Tool{NewDaemonTool(nil), NewWorkerTool()}, capability.New(), nil)
	msg := s.HandleMessage(t.Context(), json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	response, ok := msg.(gomcp.JSONRPCResponse)
	if !ok {
		t.Fatalf("list tools = %+v", msg)
	}
	raw, err := json.Marshal(response.Result)
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct {
		Tools []gomcp.Tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog.Tools {
		switch tool.Name {
		case "worker":
			actions := extractEnumFromDef(t, tool)
			for _, required := range []string{"liveness", "escalations"} {
				if !slices.Contains(actions, required) {
					t.Errorf("registered worker actions = %v, missing %s", actions, required)
				}
			}
			view, _ := tool.InputSchema.Properties["view"].(map[string]any)
			if !reflect.DeepEqual(view["enum"], []any{"roster", "execution", "registry"}) || view["default"] != "roster" {
				t.Errorf("worker list view schema = %v", view)
			}
		case "daemon":
			actions := extractEnumFromDef(t, tool)
			for _, row := range observationRetirements {
				if !slices.Contains(actions, row.action) || !strings.Contains(tool.Description, row.message) {
					t.Errorf("retirement for %s absent from discovery", row.name)
				}
			}
			if slices.Contains(actions, "run") {
				t.Error("removed run exposed")
			}
		}
	}
	if len(catalog.Tools) != 2 {
		t.Fatalf("expected both tools, got %s", raw)
	}
}
