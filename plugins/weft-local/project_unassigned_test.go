package weftlocal

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"sort"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type unassignedResponse struct {
	Found    int            `json:"found"`
	Reported int            `json:"reported"`
	ActedOn  int            `json:"acted_on"`
	DryRun   bool           `json:"dry_run"`
	Counts   map[string]int `json:"counts"`
	Items    []struct {
		EntityType         string  `json:"entity_type"`
		ID                 string  `json:"id"`
		Reason             string  `json:"reason"`
		EffectiveProjectID *string `json:"effective_project_id"`
	} `json:"items"`
	Pagination probePagination `json:"pagination"`
	Applied    struct {
		IncludeArchived bool `json:"include_archived"`
	} `json:"applied_filters"`
}

func reportUnassigned(t *testing.T, p *Plugin, args map[string]any) unassignedResponse {
	t.Helper()
	args["action"] = "report_unassigned"
	raw, err := p.HandleRequest(t.Context(), "projects", mustMarshal(t, args))
	if err != nil {
		t.Fatal(err)
	}
	var v unassignedResponse
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Both the durable database image and SQLite's connection write counter must
// stay unchanged: even a no-op UPDATE counts as a write.
func unassignedSnapshot(t *testing.T, db *sql.DB) ([32]byte, int) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatal(err)
	}
	var seq, changes int
	var name, path string
	if err := db.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT total_changes()").Scan(&changes); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data), changes
}

func TestProjectUnassignedReport(t *testing.T) {
	f := newReadScopeFixture(t)
	// Materialize legacy empty ownership without weakening production FKs.
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(t.Context(), "PRAGMA foreign_keys=OFF"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"releases", "tasks", "epics", "decisions"} {
		if _, err = conn.ExecContext(t.Context(), "UPDATE "+table+" SET project_id='' WHERE id=?", f.ids[table][0]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = conn.ExecContext(t.Context(), "UPDATE releases SET status='archived' WHERE id=?", f.ids["releases"][0]); err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(t.Context(), "PRAGMA foreign_keys=ON"); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_WORKSPACE", "")
	want := []string{}
	for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions"} {
		want = append(want, entity+":"+f.ids[entity][0])
	}
	sort.Strings(want)
	for _, dry := range []bool{false, true} {
		before, writes := unassignedSnapshot(t, f.store.DB())
		v := reportUnassigned(t, f.plugin, map[string]any{"dry_run": dry})
		after, writesAfter := unassignedSnapshot(t, f.store.DB())
		if before != after || writes != writesAfter {
			t.Fatalf("report wrote to store: writes %d -> %d; hash equal=%v", writes, writesAfter, before == after)
		}
		if v.Found != 6 || v.Reported != 6 || v.ActedOn != 0 || v.DryRun != dry || !v.Applied.IncludeArchived {
			t.Fatalf("report counts/options: %+v", v)
		}
		if len(v.Counts) != 6 {
			t.Fatalf("missing per-type counts: %+v", v.Counts)
		}
		got := []string{}
		for _, row := range v.Items {
			got = append(got, row.EntityType+":"+row.ID)
			if v.Counts[row.EntityType] != 1 || row.Reason == "" || row.EffectiveProjectID != nil {
				t.Fatalf("row/count: %+v %+v", row, v.Counts)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("report skipped entity or changed ordering: got %v want %v", got, want)
		}
		if v.Pagination.Limit != 200 || v.Pagination.Count != 6 || v.Pagination.HasMore {
			t.Fatalf("default pagination: %+v", v.Pagination)
		}
		again := reportUnassigned(t, f.plugin, map[string]any{"dry_run": dry})
		if !reflect.DeepEqual(v, again) {
			t.Fatal("unchanged store report is not repeatable")
		}
	}
	page := reportUnassigned(t, f.plugin, map[string]any{"limit": 2, "offset": 2})
	got := []string{}
	for _, row := range page.Items {
		got = append(got, row.EntityType+":"+row.ID)
	}
	if !reflect.DeepEqual(got, want[2:4]) || page.Found != 6 || page.Reported != 2 || page.Pagination.Offset != 2 || !page.Pagination.HasMore {
		t.Fatalf("pagination: %+v", page)
	}
	end := reportUnassigned(t, f.plugin, map[string]any{"limit": 2, "offset": 6})
	if end.Found != 6 || end.Reported != 0 || end.Items == nil || end.Pagination.HasMore {
		t.Fatalf("end page: %+v", end)
	}
}

func TestProjectUnassignedEmptyAndValidation(t *testing.T) {
	p, _ := newKnowledgePagingPlugin(t)
	v := reportUnassigned(t, p, map[string]any{})
	if v.Found != 0 || v.Reported != 0 || v.ActedOn != 0 || v.Items == nil || len(v.Counts) != 6 {
		t.Fatalf("empty inventory not explicit: %+v", v)
	}
	for _, entity := range []string{"releases", "tasks", "epics", "journeys", "designs", "decisions"} {
		if count, ok := v.Counts[entity]; !ok || count != 0 {
			t.Fatalf("missing zero count for %s", entity)
		}
	}
	for _, args := range []map[string]any{{"limit": 0}, {"limit": -1}, {"limit": 1001}, {"offset": -1}} {
		args["action"] = "report_unassigned"
		if _, err := p.HandleRequest(t.Context(), "projects", mustMarshal(t, args)); err == nil {
			t.Fatalf("invalid pagination accepted: %v", args)
		}
	}
}

func TestReportUnassignedPaginationErrorClassification(t *testing.T) {
	p, store := newKnowledgePagingPlugin(t)
	for _, pagination := range [][2]int{{0, 0}, {-1, 0}, {1001, 0}, {1, -1}} {
		_, err := store.ReportUnassigned(t.Context(), pagination[0], pagination[1])
		if !errors.Is(err, model.ErrInvalid) {
			t.Errorf("storage pagination %v: expected ErrInvalid, got %v", pagination, err)
		}
		mapped := mapError(err, "project")
		var pe *ProtocolError
		if !errors.As(mapped, &pe) || pe.Code != "INVALID_PARAMS" {
			t.Errorf("storage error protocol mapping: %v", mapped)
		}
		_, err = p.HandleRequest(t.Context(), "projects", mustMarshal(t, map[string]any{"action": "report_unassigned", "limit": pagination[0], "offset": pagination[1]}))
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" {
			t.Errorf("handler pagination %v: %v", pagination, err)
		}
	}
}
