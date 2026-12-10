package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestWorkspaceProtocol(t *testing.T) {
	s, e := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), "", false)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	p, e := s.CreateProject(context.Background(), model.CreateProject{Name: "project"})
	if e != nil {
		t.Fatal(e)
	}
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, s)
	call := func(method, entity string, body any) map[string]any {
		t.Helper()
		raw, e := json.Marshal(map[string]any{"entity": entity, "body": body})
		if e != nil {
			t.Fatal(e)
		}
		out, e := d.handlerFor(method)(context.Background(), raw)
		if e != nil {
			t.Fatal(e)
		}
		var v map[string]any
		if e = json.Unmarshal(out, &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	w := call("create", "workspaces", map[string]string{"name": "main", "description": "fixture"})
	a := call("create", "workspace_assignments", map[string]string{"workspace_name": "main", "project_id": p.ID})
	if a["workspace_id"] != w["id"] || a["workspace_name"] != "main" || a["project_id"] != p.ID {
		t.Fatalf("%v", a)
	}
	if again := call("create", "workspace_assignments", map[string]string{"workspace_name": "main", "project_id": p.ID}); again["id"] != a["id"] {
		t.Fatal("assign is not idempotent")
	}
	list := call("list", "workspaces", nil)
	if len(list["items"].([]any)) != 1 || list["pagination"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("%v", list)
	}
	call("delete", "workspace_assignments", map[string]string{"workspace_name": "main", "project_id": p.ID})
	call("delete", "workspace_assignments", map[string]string{"workspace_name": "main", "project_id": p.ID})
}

func TestWorkspaceProtocolValidationAndListShape(t *testing.T) {
	ctx := context.Background()
	s, err := sqlite.New(filepath.Join(t.TempDir(), "sdlc.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	d := newStorageDispatcher()
	registerBuiltinHandlers(d, s)
	t.Run("empty-lists-are-arrays", func(t *testing.T) {
		for _, entity := range []string{"workspaces", "workspace_assignments"} {
			params, _ := json.Marshal(map[string]any{"entity": entity, "filter": map[string]string{"workspace_name": "main"}})
			out, err := d.handlerFor("list")(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Items      json.RawMessage `json:"items"`
				Pagination struct {
					Total int `json:"total"`
				} `json:"pagination"`
			}
			if err := json.Unmarshal(out, &envelope); err != nil {
				t.Fatal(err)
			}
			if string(envelope.Items) != "[]" || envelope.Pagination.Total != 0 {
				t.Fatalf("%s: %s", entity, out)
			}
			t.Logf("%s: %s", entity, out)
		}
	})
	t.Run("assignment-required-fields", func(t *testing.T) {
		for _, method := range []string{"create", "delete"} {
			for _, body := range []string{`{}`, `{"workspace_name":"main"}`, `{"project_id":"p"}`, `{"workspace_name":" ","project_id":"p"}`} {
				_, err := d.handlerFor(method)(ctx, json.RawMessage(`{"entity":"workspace_assignments","body":`+body+`}`))
				var pe *ProtocolError
				if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Message != "missing required fields: workspace_name and project_id" {
					t.Errorf("%s %s: %v", method, body, err)
				}
			}
		}
	})
	t.Run("get-requires-identity", func(t *testing.T) {
		for _, params := range []string{`{"entity":"workspaces"}`, `{"entity":"workspaces","filter":{},"id":""}`, `{"entity":"workspaces","filter":null}`} {
			_, err := d.handlerFor("get")(ctx, json.RawMessage(params))
			var protocolErr *ProtocolError
			if !errors.As(err, &protocolErr) || protocolErr.Code != "INVALID_PARAMS" {
				t.Errorf("%s: want INVALID_PARAMS, got %v", params, err)
			}
		}
	})
	w, err := s.CreateWorkspace(ctx, model.CreateWorkspace{Name: "main"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "project"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AssignWorkspace(ctx, "main", p.ID); err != nil {
		t.Fatal(err)
	}
	t.Run("get-name-and-id-alias", func(t *testing.T) {
		for _, params := range []string{`{"entity":"workspaces","filter":{"name":"main"}}`, `{"entity":"workspaces","id":"main"}`} {
			out, err := d.handlerFor("get")(ctx, json.RawMessage(params))
			if err != nil {
				t.Fatal(err)
			}
			var got model.Workspace
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			if got.ID != w.ID {
				t.Fatalf("got %s want %s", got.ID, w.ID)
			}
		}
		_, err := d.handlerFor("get")(ctx, json.RawMessage(`{"entity":"workspaces","id":"unknown"}`))
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != ProtocolCodeNotFound {
			t.Fatalf("valid missing name: %v", err)
		}
	})
	t.Run("list-reads-filter-only", func(t *testing.T) {
		for _, tc := range []struct {
			params string
			count  int
		}{
			{`{"entity":"workspace_assignments","filter":{"workspace_name":"main"}}`, 1},
			{`{"entity":"workspace_assignments","body":{"workspace_name":"main"}}`, 0},
			{`{"entity":"workspace_assignments","filter":{"workspace_name":"main"},"body":"not-a-filter"}`, 1},
			{`{"entity":"workspace_assignments","filter":{"workspace_name":"unknown"},"body":{"workspace_name":"main"}}`, 0},
		} {
			out, err := d.handlerFor("list")(ctx, json.RawMessage(tc.params))
			if err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Items []model.WorkspaceAssignment `json:"items"`
			}
			if err := json.Unmarshal(out, &envelope); err != nil {
				t.Fatal(err)
			}
			if len(envelope.Items) != tc.count {
				t.Fatalf("%s: got %s want %d", tc.params, out, tc.count)
			}
			t.Logf("params=%s count=%d", tc.params, len(envelope.Items))
		}
	})
}
