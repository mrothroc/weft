package weftlocal

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type statusHistoryReadStore struct {
	storage.Store
	t          *testing.T
	rows       []model.StatusTransition
	listCalls  int
	filters    []storage.StatusLogFilter
	failWrites bool
}

func (s *statusHistoryReadStore) ListStatusTransitions(_ context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	s.listCalls++
	s.filters = append(s.filters, filter)

	start := filter.Offset
	if start > len(s.rows) {
		start = len(s.rows)
	}
	end := len(s.rows)
	if filter.Limit > 0 && start+filter.Limit < end {
		end = start + filter.Limit
	}
	return append([]model.StatusTransition(nil), s.rows[start:end]...), nil
}

func (s *statusHistoryReadStore) CreateStatusTransition(context.Context, model.CreateStatusTransition) (*model.StatusTransition, error) {
	if s.failWrites {
		s.t.Fatal("list_status_history invoked the status-log write path")
	}
	return nil, nil
}

func (s *statusHistoryReadStore) Close() error { return nil }

func newStatusHistoryTestPlugin(t *testing.T, store *statusHistoryReadStore) *Plugin {
	t.Helper()
	store.t = t
	p, err := New("", WithStore(store))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func TestTasksListStatusHistoryRequiresTaskID(t *testing.T) {
	store := &statusHistoryReadStore{}
	p := newStatusHistoryTestPlugin(t, store)

	_, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{
		"action": "list_status_history",
	}))
	if err == nil {
		t.Fatal("list_status_history without task_id returned nil error")
	}
	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProtocolError", err, err)
	}
	if protocolErr.Code != "INVALID_PARAMS" || protocolErr.Message != "missing required field: task_id" {
		t.Fatalf("error = %#v, want clear missing task_id INVALID_PARAMS error", protocolErr)
	}
	if store.listCalls != 0 {
		t.Fatalf("ListStatusTransitions calls = %d, want 0", store.listCalls)
	}
}

func TestTasksListStatusHistoryRejectsNegativeOffset(t *testing.T) {
	store := &statusHistoryReadStore{}
	p := newStatusHistoryTestPlugin(t, store)

	_, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{
		"action":  "list_status_history",
		"task_id": "task-1",
		"offset":  -1,
	}))
	if err == nil {
		t.Fatal("list_status_history with negative offset returned nil error")
	}
	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("error = %T %v, want *ProtocolError", err, err)
	}
	if protocolErr.Code != "INVALID_PARAMS" || protocolErr.Message != "pagination start index must be non-negative" {
		t.Fatalf("error = %#v, want clear negative-offset INVALID_PARAMS error", protocolErr)
	}
	if store.listCalls != 0 {
		t.Fatalf("ListStatusTransitions calls = %d, want 0", store.listCalls)
	}
}

func TestTasksListStatusHistoryCanonicalResponse(t *testing.T) {
	newer := time.Date(2026, 8, 14, 1, 2, 4, 120_000_000, time.FixedZone("AEST", 10*60*60))
	wholeSecond := time.Date(2026, 8, 14, 1, 2, 3, 0, time.UTC)
	store := &statusHistoryReadStore{rows: []model.StatusTransition{
		{
			ID: "ignored-in-wire", TaskID: "task-1", FromStatus: "claimed", ToStatus: "in_progress",
			ChangedAt: newer, ChangedBy: "agent-new", Reason: "started",
		},
		{
			ID: "also-ignored", TaskID: "task-1", FromStatus: "todo", ToStatus: "claimed",
			ChangedAt: wholeSecond, ChangedBy: "agent-old", Reason: "claimed",
		},
	}}
	p := newStatusHistoryTestPlugin(t, store)

	raw, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{
		"action": "list_status_history",
		"id":     "task-1",
	}))
	if err != nil {
		t.Fatalf("list_status_history: %v", err)
	}

	var got struct {
		Action  string `json:"action"`
		Success bool   `json:"success"`
		TaskID  string `json:"task_id"`
		History []struct {
			TaskID       string `json:"task_id"`
			OldStatus    string `json:"old_status"`
			NewStatus    string `json:"new_status"`
			ChangedAt    string `json:"changed_at"`
			ChangedBy    string `json:"changed_by"`
			ChangeReason string `json:"change_reason"`
		} `json:"history"`
		Count      int `json:"count"`
		Pagination struct {
			Limit    int  `json:"limit"`
			Offset   int  `json:"offset"`
			Returned int  `json:"returned"`
			HasMore  bool `json:"has_more"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if got.Action != "list_status_history" || !got.Success || got.TaskID != "task-1" {
		t.Fatalf("response identity = action %q success %v task_id %q", got.Action, got.Success, got.TaskID)
	}
	if got.Count != 2 || got.Pagination.Returned != 2 || got.Pagination.Limit != 50 || got.Pagination.Offset != 0 || got.Pagination.HasMore {
		t.Fatalf("response pagination = count %d pagination %+v", got.Count, got.Pagination)
	}
	if len(got.History) != 2 {
		t.Fatalf("history length = %d, want 2", len(got.History))
	}
	if got.History[0].ChangedBy != "agent-new" || got.History[1].ChangedBy != "agent-old" {
		t.Fatalf("history order = [%q, %q], want newest first", got.History[0].ChangedBy, got.History[1].ChangedBy)
	}
	if got.History[0].TaskID != "task-1" || got.History[0].OldStatus != "claimed" || got.History[0].NewStatus != "in_progress" || got.History[0].ChangeReason != "started" {
		t.Fatalf("mapped newest history entry = %+v", got.History[0])
	}
	if got.History[1].ChangedAt != "2026-08-14T01:02:03.000000000Z" {
		t.Fatalf("whole-second changed_at = %q, want fixed-width UTC", got.History[1].ChangedAt)
	}
	if got.History[0].ChangedAt != "2026-08-13T15:02:04.120000000Z" {
		t.Fatalf("non-UTC changed_at = %q, want fixed-width UTC", got.History[0].ChangedAt)
	}
	if len(store.filters) != 1 {
		t.Fatalf("filters = %d, want 1", len(store.filters))
	}
	wantFilter := storage.StatusLogFilter{TaskID: "task-1", Limit: 51, Offset: 0, Descending: true}
	if !reflect.DeepEqual(store.filters[0], wantFilter) {
		t.Fatalf("filter = %+v, want %+v", store.filters[0], wantFilter)
	}

	var rawObject map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawObject); err != nil {
		t.Fatalf("unmarshal raw response object: %v", err)
	}
	assertJSONKeys(t, rawObject, "action", "success", "task_id", "history", "count", "pagination")
	var rawHistory []map[string]json.RawMessage
	if err := json.Unmarshal(rawObject["history"], &rawHistory); err != nil {
		t.Fatalf("unmarshal raw history: %v", err)
	}
	assertJSONKeys(t, rawHistory[0], "task_id", "old_status", "new_status", "changed_at", "changed_by", "change_reason")
	var rawPagination map[string]json.RawMessage
	if err := json.Unmarshal(rawObject["pagination"], &rawPagination); err != nil {
		t.Fatalf("unmarshal raw pagination: %v", err)
	}
	assertJSONKeys(t, rawPagination, "limit", "offset", "returned", "has_more")
}

func TestTasksListStatusHistoryPagination(t *testing.T) {
	tests := []struct {
		name           string
		limit          int
		offset         int
		rowCount       int
		wantStoreLimit int
		wantLimit      int
		wantReturned   int
		wantHasMore    bool
	}{
		{name: "default limit", rowCount: 1, wantStoreLimit: 51, wantLimit: 50, wantReturned: 1},
		{name: "limit clamps to 200", limit: 999, rowCount: 1, wantStoreLimit: 201, wantLimit: 200, wantReturned: 1},
		{name: "offset is forwarded", limit: 2, offset: 2, rowCount: 4, wantStoreLimit: 3, wantLimit: 2, wantReturned: 2},
		{name: "full page without probe row has no more", limit: 2, rowCount: 2, wantStoreLimit: 3, wantLimit: 2, wantReturned: 2},
		{name: "probe row proves more", limit: 2, rowCount: 3, wantStoreLimit: 3, wantLimit: 2, wantReturned: 2, wantHasMore: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]model.StatusTransition, tc.rowCount)
			for i := range rows {
				rows[i] = model.StatusTransition{TaskID: "task-1", ChangedBy: "agent"}
			}
			store := &statusHistoryReadStore{rows: rows}
			p := newStatusHistoryTestPlugin(t, store)
			raw, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{
				"action":  "list_status_history",
				"task_id": "task-1",
				"limit":   tc.limit,
				"offset":  tc.offset,
			}))
			if err != nil {
				t.Fatalf("list_status_history: %v", err)
			}
			var got struct {
				History    []json.RawMessage `json:"history"`
				Count      int               `json:"count"`
				Pagination struct {
					Limit    int  `json:"limit"`
					Offset   int  `json:"offset"`
					Returned int  `json:"returned"`
					HasMore  bool `json:"has_more"`
				} `json:"pagination"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal response: %v", err)
			}
			if len(store.filters) != 1 || store.filters[0].Limit != tc.wantStoreLimit || store.filters[0].Offset != tc.offset || !store.filters[0].Descending {
				t.Fatalf("store filter = %+v, want limit=%d offset=%d descending=true", store.filters, tc.wantStoreLimit, tc.offset)
			}
			if got.Count != tc.wantReturned || len(got.History) != tc.wantReturned || got.Pagination.Returned != tc.wantReturned || got.Pagination.Limit != tc.wantLimit || got.Pagination.Offset != tc.offset || got.Pagination.HasMore != tc.wantHasMore {
				t.Fatalf("response = history=%d count=%d pagination=%+v", len(got.History), got.Count, got.Pagination)
			}
		})
	}
}

func TestTasksListStatusHistoryReadOnly(t *testing.T) {
	store := &statusHistoryReadStore{
		rows:       []model.StatusTransition{{TaskID: "task-1"}},
		failWrites: true,
	}
	p := newStatusHistoryTestPlugin(t, store)

	if _, err := p.HandleRequest(context.Background(), "tasks", mustMarshal(t, map[string]any{
		"action":  "list_status_history",
		"task_id": "task-1",
	})); err != nil {
		t.Fatalf("list_status_history: %v", err)
	}
	if store.listCalls != 1 {
		t.Fatalf("ListStatusTransitions calls = %d, want 1", store.listCalls)
	}
}

func assertJSONKeys(t *testing.T, got map[string]json.RawMessage, want ...string) {
	t.Helper()
	gotKeys := make([]string, 0, len(got))
	for key := range got {
		gotKeys = append(gotKeys, key)
	}
	sort.Strings(gotKeys)
	sort.Strings(want)
	if !reflect.DeepEqual(gotKeys, want) {
		t.Fatalf("JSON keys = %v, want %v", gotKeys, want)
	}
}
