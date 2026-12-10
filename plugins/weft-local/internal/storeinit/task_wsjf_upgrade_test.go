package storeinit_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestOpenSQLiteTaskWSJFUpgrade(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "upgrade.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	historical, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(historical)); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != 70 {
		t.Fatalf("fixture version = %d, err = %v", version, err)
	}
	const stamp = "2026-01-01T00:00:00.123456789Z"
	for _, query := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','Planning','" + stamp + "','" + stamp + "')",
		"INSERT INTO tasks(id,project_id,title,priority,estimated_hours,created_at,updated_at) VALUES('task','project','Historical task','high',4.25,'" + stamp + "','" + stamp + "')",
		"INSERT INTO task_status_log(id,task_id,from_status,to_status,changed_by,changed_at) VALUES('history','task','todo','design_ready','planner','" + stamp + "')",
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	const legacyRow = "SELECT rowid,id,project_id,title,priority,estimated_hours,created_at,updated_at FROM tasks WHERE id='task'"
	snapshot := func(db *sql.DB) []any {
		t.Helper()
		values := make([]any, 8)
		destinations := make([]any, len(values))
		for i := range values {
			destinations[i] = &values[i]
		}
		if err := db.QueryRow(legacyRow).Scan(destinations...); err != nil {
			t.Fatal(err)
		}
		return values
	}
	before := snapshot(db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = opened.Close() })
	upgraded := opened.(*sqlite.SQLiteStore).DB()
	if err := upgraded.QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != sqlite.SchemaVersion {
		t.Fatalf("upgraded version = %d, err = %v", version, err)
	}
	if got := snapshot(upgraded); !reflect.DeepEqual(got, before) {
		t.Fatalf("task changed: got %v, want %v", got, before)
	}
	var historyCount int
	if err := upgraded.QueryRow("SELECT count(*) FROM task_status_log WHERE task_id='task' AND id='history'").Scan(&historyCount); err != nil || historyCount != 1 {
		t.Fatalf("task history: count=%d err=%v", historyCount, err)
	}
	var absent bool
	err = upgraded.QueryRow(`SELECT wsjf_user_value IS NULL AND wsjf_time_criticality IS NULL
		AND wsjf_risk_reduction IS NULL AND wsjf_job_size IS NULL AND wsjf_scored_by IS NULL
		AND wsjf_scored_at IS NULL FROM tasks WHERE id='task'`).Scan(&absent)
	if err != nil || !absent {
		t.Fatalf("historical row must have six nullable score columns: absent=%v err=%v", absent, err)
	}
	task, err := opened.GetTask(context.Background(), "task")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"wsjf", "wsjf_user_value", "wsjf_time_criticality", "wsjf_risk_reduction", "wsjf_job_size", "wsjf_scored_by", "wsjf_scored_at"} {
		if _, exists := fields[key]; exists {
			t.Errorf("unscored task emitted %s: %s", key, payload)
		}
	}
	fresh, err := storeinit.OpenSQLite(filepath.Join(root, "fresh.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	if got, want := upgradeColumnNames(t, upgraded, "tasks"), upgradeColumnNames(t, fresh.(*sqlite.SQLiteStore).DB(), "tasks"); !reflect.DeepEqual(got, want) {
		t.Fatalf("upgrade columns differ from fresh: got %v, want %v", got, want)
	}
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if got := snapshot(reopened.(*sqlite.SQLiteStore).DB()); !reflect.DeepEqual(got, before) {
		t.Fatalf("reopening changed historical task: %v", got)
	}
}
