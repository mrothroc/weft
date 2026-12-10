package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestRunInspectConfirmedEngineFailure(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, storepaths.DirName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, storepaths.DaemonDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	const payload = `{"kind":"fail","version":1,"value":{"command":{"message":"ENGINE_RATE_LIMITED: stderr_tail (truncated): retained stderr"}}}`
	if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('one','fixture',1,'fail','confirmed',?),('two','fixture',2,'fail','pending','{}')", payload); err != nil {
		t.Fatal(err)
	}

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&output)
	cmd.Flags().String("root", root, "")
	cmd.Flags().String("run-id", "fixture", "")
	if err := runInspect(cmd, nil, runtimepath.CaptureProcess()); err != nil {
		t.Fatal(err)
	}
	var report struct {
		RunID             string                     `json:"run_id"`
		Attempt           uint64                     `json:"attempt"`
		TerminalConfirmed bool                       `json:"terminal_confirmed"`
		Diagnostic        executor.FailureDiagnostic `json:"diagnostic"`
	}
	if err := json.Unmarshal(output.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	want := executor.FailureDiagnostic{Reason: executor.EngineRateLimited, Message: "retained stderr", MessageTruncated: true}
	if report.RunID != "fixture" || report.Attempt != 1 || !report.TerminalConfirmed || report.Diagnostic != want {
		t.Fatalf("unexpected inspection result: %+v", report)
	}
}

func seedAdhocOperation(t *testing.T, root, payload string) {
	t.Helper()
	dir := filepath.Join(root, storepaths.DirName)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, storepaths.DaemonDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	if payload == "" {
		return
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('one','fixture',1,'fail','confirmed',?)", payload); err != nil {
		t.Fatal(err)
	}
}

func inspectFixture(t *testing.T, root string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&output)
	cmd.Flags().String("root", root, "")
	cmd.Flags().String("run-id", "fixture", "")
	err := runInspect(cmd, nil, runtimepath.CaptureProcess())
	return output.String(), err
}

// TestRunInspectReportsTerminalWithoutEngineDiagnostic pins the first-use
// path: a foreground run that failed with an adapter-classified error (no
// engine-exit tail) still has a confirmed terminal record, and run inspect
// prints it instead of claiming nothing was retained.
func TestRunInspectReportsTerminalWithoutEngineDiagnostic(t *testing.T) {
	const reason = "[claude:api_error] claude exited with code 1 (authentication_failed): Not logged in"
	root := t.TempDir()
	seedAdhocOperation(t, root, `{"kind":"fail","version":1,"value":{"reason":"`+reason+`"}}`)
	out, err := inspectFixture(t, root)
	if err != nil {
		t.Fatalf("run inspect refused a confirmed terminal: %v", err)
	}
	var report struct {
		RunID             string          `json:"run_id"`
		Attempt           uint64          `json:"attempt"`
		TerminalConfirmed bool            `json:"terminal_confirmed"`
		Diagnostic        json.RawMessage `json:"diagnostic"`
		Terminal          struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		} `json:"terminal"`
	}
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("decode %q: %v", out, err)
	}
	if report.RunID != "fixture" || report.Attempt != 1 || !report.TerminalConfirmed ||
		string(report.Diagnostic) != "null" || report.Terminal.Kind != "fail" || report.Terminal.Reason != reason {
		t.Fatalf("unexpected inspection result: %s", out)
	}
}

// TestRunInspectWithoutTerminalRecordRefuses keeps the refusal for a run with
// no terminal record at all.
func TestRunInspectWithoutTerminalRecordRefuses(t *testing.T) {
	root := t.TempDir()
	seedAdhocOperation(t, root, "")
	out, err := inspectFixture(t, root)
	if err == nil || out != "" {
		t.Fatalf("expected a refusal with empty stdout, got out=%q err=%v", out, err)
	}
	if !strings.Contains(err.Error(), "no terminal record") {
		t.Fatalf("refusal should say no terminal record was retained: %v", err)
	}
}
