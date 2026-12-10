package storeinit_test

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func TestOpenSQLite_ReleaseAdditionUsesInheritedUpgrade(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "upgraded.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	prior, err := os.ReadFile("../storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, string(prior)); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-01-01T00:00:00.000000000Z"
	for _, q := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('p','Project',?,?)",
		"INSERT INTO releases(id,project_id,name,status,created_at,updated_at) VALUES('r','p','Release','in_progress',?,?)",
		"INSERT INTO tasks(id,project_id,title,status,created_at,updated_at) VALUES('t','p','Task','todo',?,?)",
	} {
		if _, err := raw.ExecContext(ctx, q, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.ExecContext(ctx, `INSERT INTO task_status_log
		(id,task_id,from_status,to_status,changed_by,changed_at,reason) VALUES('original','t','blocked','todo','operator',?,'restored')`, stamp); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	destination, approver, reason := "r", "operator", "required repair"
	svc := runtimeinit.NewRootTaskService(store, root, false)
	if _, err := svc.UpdateData(ctx, "t", service.TaskDataUpdate{
		Fields:          service.TaskDataFields{ReleaseID: &destination},
		ReleaseAddition: taskpolicy.ReleaseAdditionApproval{ApprovedBy: &approver, Reason: &reason},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	db := reopened.(*sqlite.SQLiteStore)
	var schemaVersion int
	if err := db.DB().QueryRowContext(ctx, "SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&schemaVersion); err != nil || schemaVersion != sqlite.SchemaVersion {
		t.Fatalf("schema version %d: %v", schemaVersion, err)
	}
	task, err := db.GetTask(ctx, "t")
	if err != nil || task.ReleaseID != destination || task.Status != model.TaskStatusTodo {
		t.Fatalf("restored task = %+v, %v", task, err)
	}
	rows, err := db.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: "t"})
	if err != nil || len(rows) != 2 || rows[0].ID != "original" || rows[0].Reason != "restored" ||
		rows[1].ActionAudit == nil || rows[1].ActionAudit.ReleaseAddition == nil ||
		rows[1].ActionAudit.ReleaseAddition.ReleaseID != destination || rows[1].ChangedBy != approver || rows[1].Reason != reason {
		t.Fatalf("reopened history = %+v, %v", rows, err)
	}
}
