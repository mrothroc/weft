package pluginserver

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"testing/synctest"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestDecisionAwaitSharesSessionWithWriter(t *testing.T) {
	p, err := weftlocal.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	project, err := p.HandleRequest(t.Context(), "projects", json.RawMessage(`{"action":"create","name":"choices"}`))
	if err != nil {
		t.Fatal(err)
	}
	var pr struct{ ID string }
	if err := json.Unmarshal(project, &pr); err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	RegisterPluginHandlers(registry, p)
	for _, action := range []string{"answer", "cancel"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				session := startFramedTestSession(t, registry, nil)
				send := func(id string, params map[string]any) {
					session.send(framedRequest("tools", "handle", id, map[string]any{"tool": "decisions", "arguments": params}))
				}
				send("ask", map[string]any{"action": "request", "project_id": pr.ID, "question": "Choose", "options": []map[string]string{{"key": "ok", "label": "OK"}}})
				r := session.response()
				var created struct {
					ID string `json:"request_id"`
				}
				if r.Error != nil || json.Unmarshal(r.Result, &created) != nil || created.ID == "" {
					t.Fatalf("request: %+v", r)
				}
				for i := range maxConcurrentRequests {
					send(fmt.Sprint(i), map[string]any{"action": "await", "request_id": created.ID})
					synctest.Wait()
				}
				overflow := session.response()
				if overflow.RequestID != fmt.Sprint(maxConcurrentRequests-1) || overflow.Error == nil || overflow.Error.Code != "RESOURCE_EXHAUSTED" {
					t.Fatalf("overflow: %+v", overflow)
				}
				cmd := map[string]any{"action": action, "request_id": created.ID}
				if action == "answer" {
					cmd["option"] = "ok"
					cmd["decided_by"] = "human"
				}
				send("writer", cmd)
				if r := session.response(); r.RequestID != "writer" || r.Error != nil {
					t.Fatalf("blocked writer: %+v", r)
				}
				for range maxConcurrentRequests - 1 {
					r := session.response()
					var wait struct {
						TimedOut bool `json:"timed_out"`
						Request  struct{ State string }
					}
					want := map[string]string{"answer": "answered", "cancel": "cancelled"}[action]
					if r.Error != nil || json.Unmarshal(r.Result, &wait) != nil || wait.TimedOut || wait.Request.State != want {
						t.Fatalf("await: %+v", r)
					}
				}
			})
		})
	}
}

func TestDecisionAwaitInvalidEnvelopeIsGlobal(t *testing.T) {
	for _, raw := range []string{
		`{"tool":"other","arguments":{"action":"await","request_id":"p.a"}}`,
		`{"tool":"decisions","arguments":{"action":"await","action":"answer","request_id":"p.a"}}`,
		`{"tool":"decisions","arguments":{"action":"await","request_id":"p.a","extra":0}}`,
		`{"tool":"decisions","arguments":{"action":"await","request_id":"p.a","timeout_seconds":21}}`,
	} {
		req := transport.Request{Component: "tools", Method: "handle", Params: json.RawMessage(raw)}
		if !requestOrders[key("tools", "handle")](req).global {
			t.Errorf("lost barrier: %s", raw)
		}
	}
}

func TestDecisionAwaitDirectOrdering(t *testing.T) {
	for _, tc := range []struct {
		component, method, raw string
		observer               bool
	}{
		{"decisions", "await", `{"request_id":"r.opaque"}`, true},
		{"decisions", "answer", `{"request_id":"r.opaque","option":"choice_1","decided_by":"human"}`, false},
		{"tasks", "resolve_escalation", `{"escalation_id":"legacy","answer":"text"}`, false},
		{"tools", "handle", `{"tool":"tasks","arguments":{"action":"resolve_escalation","id":"legacy","answer":"text"}}`, false},
	} {
		req := transport.Request{Component: tc.component, Method: tc.method, Params: json.RawMessage(tc.raw)}
		got := requestOrders[key(tc.component, tc.method)](req)
		if got.observer != tc.observer || got.settlement == tc.observer || got.global == tc.observer {
			t.Fatalf("%+v: %+v", tc, got)
		}
	}
}
