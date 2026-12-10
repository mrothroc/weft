package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

type queueReadTestStore struct {
	storage.Store
	rows   []storage.QueueReadRow
	filter storage.QueueReadFilter
	err    error
}

func TestQueueReadScopeAndPagination(t *testing.T) {
	f := newReadScopeFixture(t)
	for i, id := range f.ids["tasks"] {
		// Equal timestamps force the dispatch ID to break ties. The foreign
		// project's row sorts first so paging before scope would leak it.
		queueID := []string{"b", "c", "a"}[i]
		if _, err := f.store.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,created_at) VALUES(?,?,'{}','pending','2026-01-01 00:00:00')`, queueID, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WEFT_WORKSPACE", "union")
	for offset, wantID := range []string{"b", "c", ""} {
		got, err := queueReadCall(t, f.plugin, map[string]any{"limit": 1, "offset": offset, "state": "queued"})
		if err != nil {
			t.Fatal(err)
		}
		items := got["items"].([]any)
		wantCount := 1
		if wantID == "" {
			wantCount = 0
		}
		if len(items) != wantCount || (wantCount == 1 && items[0].(map[string]any)["queue_id"] != wantID) {
			t.Fatalf("scoped page %d: %v", offset, got)
		}
		pg := got["pagination"].(map[string]any)
		if pg["count"] != float64(wantCount) || pg["has_more"] != (offset == 0) || pg["limit"] != float64(1) || pg["offset"] != float64(offset) {
			t.Fatalf("pagination: %v", pg)
		}
		applied := got["applied_filters"].(map[string]any)
		if applied["source"] != "workspace" || applied["state"] != "queued" || applied["task_id"] != "" || applied["workspace"].(map[string]any)["name"] != "union" {
			t.Fatalf("scope echo: %v", applied)
		}
	}
	got, err := queueReadCall(t, f.plugin, map[string]any{"task_id": f.ids["tasks"][2]})
	if err != nil || len(got["items"].([]any)) != 0 {
		t.Fatalf("task filter bypassed workspace: %v / %v", got, err)
	}
	got, err = queueReadCall(t, f.plugin, map[string]any{"project_id": f.projects[2], "task_id": f.ids["tasks"][2]})
	if err != nil || len(got["items"].([]any)) != 1 {
		t.Fatalf("explicit scope: %v / %v", got, err)
	}
	applied := got["applied_filters"].(map[string]any)
	if applied["task_id"] != f.ids["tasks"][2] || applied["state"] != "" || applied["source"] != "explicit" {
		t.Fatalf("explicit echo: %v", applied)
	}
}

func (s *queueReadTestStore) Close() error { return nil }
func (s *queueReadTestStore) ListQueueRows(_ context.Context, f storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
	s.filter = f
	return s.rows, s.err
}
func queueReadCall(t *testing.T, p *Plugin, args map[string]any) (map[string]any, error) {
	t.Helper()
	args["action"] = "list_queue"
	raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
	if err != nil {
		return nil, err
	}
	var got map[string]any
	err = json.Unmarshal(raw, &got)
	return got, err
}
func TestQueueReadHandlerMapping(t *testing.T) {
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	holder := "worker"
	s := &queueReadTestStore{rows: []storage.QueueReadRow{
		{ID: "a", TaskID: "task", Status: "pending", CreatedAt: stamp},
		{ID: "b", TaskID: "task", Status: "leased", CreatedAt: stamp, LeasedBy: &holder, LeasedAt: &stamp, LeaseExpiresAt: &stamp},
		{ID: "c", TaskID: "task", Status: "completed", CreatedAt: stamp, LeasedBy: &holder, LeasedAt: &stamp, TerminalAt: &stamp},
		{ID: "d", TaskID: "task", Status: "failed", CreatedAt: stamp, LeasedBy: &holder, LeasedAt: &stamp, TerminalAt: &stamp},
	}}
	p, err := New("", WithStore(s))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	got, err := queueReadCall(t, p, map[string]any{"all_projects": true})
	if err != nil {
		t.Fatal(err)
	}
	items := got["items"].([]any)
	for i, want := range []string{"queued", "leased", "terminal", "terminal"} {
		row := items[i].(map[string]any)
		if len(row) != 9 || row["state"] != want {
			t.Fatalf("row %d: %v", i, row)
		}
		if i >= 2 {
			// A terminal row reports when the dispatch ended and who held its
			// last lease; the expired lease itself is gone.
			if row["terminal_at"] == nil || row["lease_holder"] != holder || row["leased_at"] == nil || row["lease_expires_at"] != nil {
				t.Fatalf("terminal row %d: %v", i, row)
			}
		} else if row["terminal_at"] != nil {
			t.Fatalf("non-terminal row %d reported terminal_at: %v", i, row)
		}
		kind := any(nil)
		if i == 2 {
			kind = "completed"
		}
		if i == 3 {
			kind = "failed"
		}
		if row["terminal_kind"] != kind {
			t.Fatalf("kind: %v", row)
		}
	}
	if s.filter.Limit != 51 || s.filter.ProjectIDs != nil {
		t.Fatalf("unbounded/wrong scope: %+v", s.filter)
	}
	if _, err := queueReadCall(t, p, map[string]any{"project_id": "project", "task_id": "task", "state": "terminal", "limit": 1, "offset": 2}); err != nil {
		t.Fatal(err)
	}
	if s.filter.Limit != 2 || s.filter.Offset != 2 || s.filter.TaskID != "task" || len(s.filter.Statuses) != 2 || len(s.filter.ProjectIDs) != 1 {
		t.Fatalf("filters: %+v", s.filter)
	}
	s.rows = nil
	got, err = queueReadCall(t, p, map[string]any{"all_projects": true})
	if err != nil {
		t.Fatal(err)
	}
	if got["items"] == nil || len(got["items"].([]any)) != 0 {
		t.Fatalf("empty: %v", got)
	}
	s.rows = []storage.QueueReadRow{{ID: "bad", Status: "unexpected", CreatedAt: stamp}}
	_, err = queueReadCall(t, p, map[string]any{"all_projects": true})
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INTERNAL" || !strings.Contains(pe.Message, "queue row bad") {
		t.Fatalf("unknown stored status must retain row context: %v", err)
	}
	s.err = errors.New("backend broken")
	if _, err = queueReadCall(t, p, map[string]any{"all_projects": true}); err == nil {
		t.Fatal("backend failure hidden")
	}
}
func TestQueueReadHandlerValidation(t *testing.T) {
	t.Setenv("WEFT_WORKSPACE", "")
	s := &queueReadTestStore{}
	p, err := New("", WithStore(s))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	for _, args := range []map[string]any{
		{"limit": 0}, {"limit": -1}, {"limit": 201}, {"limit": 1.5}, {"limit": "3"}, {"offset": -1}, {"offset": 0.5}, {"state": "failed"}, {"state": ""}, {"task_id": ""}, {"task_id": " "}, {"project_id": ""}, {"project_id": "x"},
	} {
		args["all_projects"] = true
		_, err := queueReadCall(t, p, args)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
			t.Errorf("invalid params %v: %v", args, err)
		}
	}
	if _, err := queueReadCall(t, p, map[string]any{"task_id": "x"}); err == nil {
		t.Fatal("task_id bypassed missing scope")
	}
}
func TestQueueReadLazyAndUnavailable(t *testing.T) {
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "queue.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlite.NewSQLiteTaskLeaser(s.DB(), "seed", []string{"codex", "engine"}).Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "orphan", RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	l := &lazyStore{dbPath: filepath.Join(root, "queue.db"), projectRoot: root, handle: storeinit.NewLazyHandle(func() (storage.Store, error) { return s, nil }, nil)}
	p, err := New("", WithStore(l))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	got, err := queueReadCall(t, p, map[string]any{"all_projects": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got["items"].([]any)) != 1 {
		t.Fatalf("lazy read: %v", got)
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET created_at='broken'`); err != nil {
		t.Fatal(err)
	}
	_, err = queueReadCall(t, p, map[string]any{"all_projects": true})
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "INTERNAL" || !strings.Contains(pe.Message, "created_at") || !strings.Contains(pe.Message, "queue row") {
		t.Fatalf("malformed stored timestamp must retain row/column context: %v", err)
	}
	for _, unsupported := range []storage.Store{&gateEvaluationReadStore{}, &lazyStore{dbPath: filepath.Join(root, "queue.db"), projectRoot: root, handle: storeinit.NewLazyHandle(func() (storage.Store, error) { return &gateEvaluationReadStore{}, nil }, nil)}} {
		p, err := New("", WithStore(unsupported))
		if err != nil {
			t.Fatal(err)
		}
		_, err = queueReadCall(t, p, map[string]any{"all_projects": true})
		_ = p.Close()
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "UNAVAILABLE" || pe.Message != "queue inspection unavailable: active storage does not support tasks list_queue" {
			t.Fatalf("unsupported: %v", err)
		}
	}
}
