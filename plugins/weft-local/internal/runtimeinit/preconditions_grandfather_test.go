package runtimeinit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestApprovedDesignIfRequired_MigrationGrandfatherBothArms(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "approval.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := os.ReadFile("../storage/sqlite/testdata/schema_v57.sql")
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(string(ddl))
	const stamp = "2026-01-01T00:00:00.000000000Z"
	exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','historical permission',?,?)`, stamp, stamp)
	for _, state := range []string{"ready_for_implementation", "design_ready"} {
		exec(`INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES(?,'project','historical work',?,?,?)`, state, state, stamp, stamp)
		exec(`INSERT INTO designs(id,task_id,content,author,status,created_at,updated_at) VALUES(?,?,'historical artifact','','approved',?,?)`, "design-"+state, state, stamp, stamp)
		exec(`INSERT INTO review_results(id,task_id,review_type,verdict,findings_json,reviewed_at,created_at) VALUES(?,?,'design','approved','[]',?,?)`, "review-"+state, state, stamp, stamp)
		exec(`INSERT INTO task_status_log(id,task_id,from_status,to_status,changed_by,changed_at,reason) VALUES(?,?,'todo','needs_design','author',?,'historical design origin')`, "origin-"+state, state, stamp)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := pluginsqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithClaimAuthorshipEnforcement())
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"ready_for_implementation", "design_ready"} {
		f := &designApprovalFixture{plugin: p, store: store, taskID: state}
		if state == "design_ready" {
			f.call(t, "tasks", map[string]any{"action": "update", "id": state, "status": "needs_design"})
		}
		raw := f.call(t, "tasks", map[string]any{"action": "claim", "task_id": state, "agent_id": "implementer"})
		if state == "ready_for_implementation" {
			assertClaimOutcome(t, raw, "UNDETERMINED")
			f.assertProceeds(t)
		} else {
			assertClaimOutcome(t, raw, "NOT_APPLICABLE")
			_, err := f.request(t, "tasks", map[string]any{"action": "update", "id": state, "status": "in_progress"})
			if err == nil || !strings.Contains(err.Error(), "designs attest") {
				t.Fatalf("not-yet-ready legacy approval admitted: %v", err)
			}
		}
		raw = f.call(t, "designs", map[string]any{"action": "get_by_task", "task_id": state})
		var got struct {
			Source string `json:"approval_source"`
			Valid  bool   `json:"approval_valid"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Valid != (state == "ready_for_implementation") {
			t.Fatalf("cutover authority mismatch: %+v", got)
		}
	}
	// Replace through the ordinary writer: the migration snapshot remains history.
	content := "historical artifact"
	if _, err := store.UpdateDesign(context.Background(), "design-ready_for_implementation", model.UpdateDesign{Content: &content}); err != nil {
		t.Fatal(err)
	}
	f := &designApprovalFixture{plugin: p, store: store, taskID: "ready_for_implementation"}
	raw := f.call(t, "designs", map[string]any{"action": "status", "task_id": f.taskID})
	if !strings.Contains(string(raw), `"approval_valid":false`) || !strings.Contains(string(raw), `"approval_source":"legacy_grandfathered"`) {
		t.Fatalf("replacement retained permission: %s", raw)
	}
}
