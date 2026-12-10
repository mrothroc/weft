package pluginadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func TestStorageAdapter_WorkSessions_WireContract(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	sessionJSON := json.RawMessage(`{
		"id":"wire-1","agent_id":"agent-a","task_id":"task-1",
		"repo_root":"/work","execution_source":"local","status":"active",
		"started_at":"2026-05-31T10:00:00Z","created_at":"2026-05-31T10:00:00Z",
		"updated_at":"2026-05-31T10:00:00Z"
	}`)
	cases := []struct {
		name, method, id string
		call             func() error
		bodyFields       []string
	}{
		{"begin", "begin", "", func() error {
			transport.response = sessionJSON
			_, err := adapter.BeginWorkSession(context.Background(), model.BeginWorkSession{
				AgentID: "agent-a", TaskID: "task-1", RepoRoot: "/work", ExecutionSource: "local",
			})
			return err
		}, []string{"AgentID", "RepoRoot"}},
		{"end", "end", "wire-1", func() error {
			transport.response = sessionJSON
			_, err := adapter.EndWorkSession(context.Background(), "wire-1", model.EndWorkSession{Status: model.WorkSessionStatusEnded, Metadata: map[string]string{"terminal_reason": "completed"}})
			return err
		}, []string{"Status", "Metadata"}},
		{"get", "get", "wire-1", func() error {
			transport.response = sessionJSON
			_, err := adapter.GetWorkSession(context.Background(), "wire-1")
			return err
		}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.call(); err != nil {
				t.Fatalf("call: %v", err)
			}
			if transport.lastComponent != "storage" || transport.lastMethod != tc.method {
				t.Errorf("route = %s/%s, want storage/%s", transport.lastComponent, transport.lastMethod, tc.method)
			}
			var envelope struct {
				Entity string          `json:"entity"`
				ID     string          `json:"id"`
				Body   json.RawMessage `json:"body"`
			}
			if err := json.Unmarshal(transport.lastParams, &envelope); err != nil {
				t.Fatalf("decode params: %v", err)
			}
			if envelope.Entity != "work_sessions" || envelope.ID != tc.id {
				t.Errorf("envelope = %+v", envelope)
			}
			for _, field := range tc.bodyFields {
				if !strings.Contains(string(envelope.Body), field) {
					t.Errorf("body missing %q: %s", field, envelope.Body)
				}
			}
		})
	}
}

func TestStorageAdapter_ListWorkSessions_WireContract(t *testing.T) {
	adapter, transport := setupStorageAdapter()
	transport.response = json.RawMessage(`[]`)
	_, err := adapter.ListWorkSessions(context.Background(), storage.WorkSessionFilter{
		AgentID: "agent-a", TaskID: "task-1", Status: model.WorkSessionStatusActive, Limit: 10,
	})
	if err != nil {
		t.Fatalf("ListWorkSessions: %v", err)
	}
	if transport.lastMethod != "list" {
		t.Errorf("method = %q, want list", transport.lastMethod)
	}
	var envelope struct {
		Entity string          `json:"entity"`
		Filter json.RawMessage `json:"filter"`
	}
	if err := json.Unmarshal(transport.lastParams, &envelope); err != nil {
		t.Fatalf("decode params: %v", err)
	}
	if envelope.Entity != "work_sessions" {
		t.Errorf("entity = %q, want work_sessions", envelope.Entity)
	}
	for _, field := range []string{"agent_id", "task_id", "status"} {
		if !strings.Contains(string(envelope.Filter), field) {
			t.Errorf("filter missing %q: %s", field, envelope.Filter)
		}
	}
}
