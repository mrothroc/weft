package adhoclease

import (
	"database/sql"
	"path/filepath"
	"testing"
)

const adapterClassifiedReason = "[claude:api_error] claude exited with code 1 (authentication_failed): Not logged in"

// TestInspectTerminalReportsReasonWithoutEngineDiagnostic pins what run
// inspect can show for a confirmed terminal whose reason is not an engine-exit
// tail, such as an adapter-classified authentication failure: the attempt,
// the terminal kind and the recorded reason, with no engine diagnostic.
func TestInspectTerminalReportsReasonWithoutEngineDiagnostic(t *testing.T) {
	op, err := NewOperation("fail", failReport{Reason: adapterClassifiedReason})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('one','fixture',1,'fail','confirmed',?)", op.Payload); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := InspectTerminal(t.Context(), path, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempt != 1 || got.Kind != "fail" || got.Reason != adapterClassifiedReason || got.Diagnostic != nil {
		t.Fatalf("unexpected terminal inspection: %+v", got)
	}
}
