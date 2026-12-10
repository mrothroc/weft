package sqlite

import (
	"errors"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestQueueReadStoredRows(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	p, err := s.CreateProject(ctx, model.CreateProject{Name: "scope"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{Title: "dispatches", ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	for i, status := range []string{"pending", "leased", "completed", "failed"} {
		id := string(rune('a' + i))
		if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,created_at,leased_by,leased_at,lease_expires_at) VALUES(?,?,'{}',?,'2026-01-01 00:00:00',NULL,NULL,NULL)`, id, task.ID, status); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,created_at) VALUES('z','orphan','{}','pending','2026-01-01 00:00:00')`); err != nil {
		t.Fatal(err)
	}
	read := func(f storage.QueueReadFilter) []storage.QueueReadRow {
		t.Helper()
		rows, err := s.ListQueueRows(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := read(storage.QueueReadFilter{Limit: 3})
	if len(rows) != 3 || rows[0].ID != "a" || rows[2].ID != "c" || rows[0].Status != "pending" || rows[0].LeasedBy != nil {
		t.Fatalf("stored rows: %+v", rows)
	}
	second := read(storage.QueueReadFilter{Limit: 3, Offset: 3})
	if len(second) != 2 || second[0].ID != "d" || second[1].TaskID != "orphan" {
		t.Fatalf("page: %+v", second)
	}
	scoped := read(storage.QueueReadFilter{ProjectIDs: []string{p.ID}, Limit: 20})
	if len(scoped) != 4 {
		t.Fatalf("scope/orphan: %+v", scoped)
	}
	if got := read(storage.QueueReadFilter{ProjectIDs: []string{}, Limit: 20}); len(got) != 0 {
		t.Fatalf("empty scope widened: %+v", got)
	}
	if got := read(storage.QueueReadFilter{ProjectIDs: []string{"other"}, Limit: 20}); len(got) != 0 {
		t.Fatalf("foreign scope: %+v", got)
	}
	if got := read(storage.QueueReadFilter{TaskID: task.ID, Statuses: []string{"completed", "failed"}, Limit: 1, Offset: 1}); len(got) != 1 || got[0].ID != "d" {
		t.Fatalf("filter/page order: %+v", got)
	}
	if got := read(storage.QueueReadFilter{TaskID: "absent", Limit: 20}); len(got) != 0 {
		t.Fatalf("absent: %+v", got)
	}
	if got := read(storage.QueueReadFilter{Limit: 20, Offset: 99}); len(got) != 0 {
		t.Fatalf("exhausted: %+v", got)
	}
	// Read cannot change persisted lease columns, including expired ones.
	if _, err := s.DB().Exec(`UPDATE task_queue SET leased_by='worker',leased_at='2000-01-01 00:00:00',lease_expires_at='2000-01-01T00:05:00Z' WHERE id='b'`); err != nil {
		t.Fatal(err)
	}
	before := read(storage.QueueReadFilter{Limit: 20})
	after := read(storage.QueueReadFilter{Limit: 20})
	if !reflect.DeepEqual(before, after) || before[1].Status != "leased" || *before[1].LeasedBy != "worker" || !before[1].LeaseExpiresAt.After(*before[1].LeasedAt) {
		t.Fatalf("lease changed: %+v", after)
	}
	for _, column := range []string{"created_at", "leased_at", "lease_expires_at", "terminal_at"} {
		t.Run(column, func(t *testing.T) {
			if _, err := s.DB().Exec(`UPDATE task_queue SET ` + column + `='bad timestamp' WHERE id='b'`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ListQueueRows(ctx, storage.QueueReadFilter{Limit: 20}); err == nil {
				t.Fatal("malformed timestamp accepted")
			}
			if _, err := s.DB().Exec(`UPDATE task_queue SET ` + column + `='2026-01-01 00:00:00' WHERE id='b'`); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestQueueReadRejectsBadPagingAsInvalid keeps the paging refusal classifiable:
// callers map model.ErrInvalid to an input error, not a store failure.
func TestQueueReadRejectsBadPagingAsInvalid(t *testing.T) {
	s := newTestStore(t)
	for _, f := range []storage.QueueReadFilter{{Limit: 0}, {Limit: -1}, {Limit: 1, Offset: -1}} {
		if _, err := s.ListQueueRows(t.Context(), f); !errors.Is(err, model.ErrInvalid) {
			t.Fatalf("ListQueueRows(%+v) error = %v, want model.ErrInvalid", f, err)
		}
	}
}
