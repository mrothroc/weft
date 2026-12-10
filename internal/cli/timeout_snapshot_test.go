package cli

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func assertSnapshotCLISourceUnchanged(t *testing.T) {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	head, status := git("rev-parse", "HEAD"), git("status", "--porcelain")
	t.Cleanup(func() {
		if git("rev-parse", "HEAD") != head || git("status", "--porcelain") != status {
			t.Error("source checkout changed during fixture")
		}
	})
}

func TestTimeoutSnapshotCLIOutput(t *testing.T) {
	assertSnapshotCLISourceUnchanged(t)
	out := dispatch.DispatchOutcome{RunID: "fixture", Observation: &worker.RunObservation{
		Terminal: executor.TerminalReceipt{Kind: executor.TerminalReportFail, Confirmed: true},
	}, Result: &dispatch.ResultReference{Kind: "git_branch", ResultKind: executor.UncommittedSnapshotReason,
		RepositoryLocator: t.TempDir(), RefName: "refs/heads/weft/lease/fixture", BaseCommit: "base", HeadCommit: "saved"}}
	for _, render := range []func(dispatch.DispatchOutcome, error) (string, error){
		func(o dispatch.DispatchOutcome, err error) (string, error) {
			var output bytes.Buffer
			e := renderDispatchOutcome(&output, o, err)
			return output.String(), e
		},
		func(o dispatch.DispatchOutcome, err error) (string, error) {
			var output bytes.Buffer
			e := renderDispatchJSON(&output, o, err)
			return output.String(), e
		},
	} {
		got, err := render(out, &executor.ExecutionTimeoutError{Timeout: time.Second})
		var exit *DispatchExitError
		if !errors.As(err, &exit) || exit.Code != 5 || !strings.Contains(got, "uncommitted_snapshot") || !strings.Contains(got, "saved") {
			t.Fatalf("snapshot output: %s, %v", got, err)
		}
		refused := out
		refused.Result = nil
		refused.SnapshotStatus, refused.SnapshotDeadline = executor.SnapshotCaptureFailed, true
		got, err = render(refused, &executor.ExecutionTimeoutError{Timeout: time.Second})
		if !errors.As(err, &exit) || exit.Code != 5 || !strings.Contains(got, "capture_failed") || !strings.Contains(got, "Recover the engine files") {
			t.Fatalf("snapshot deadline output: %s, %v", got, err)
		}
	}
}

func TestRunInspectTimeoutSnapshotWithoutLiveRef(t *testing.T) {
	for _, confirmed := range []bool{true, false} {
		t.Run(map[bool]string{true: "confirmed", false: "awaiting_terminal"}[confirmed], func(t *testing.T) {
			assertSnapshotCLISourceUnchanged(t)
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			const schema = `CREATE TABLE adhoc_operations
(operation_id TEXT, run_id TEXT, attempt TEXT, generation TEXT, lease_token TEXT, kind TEXT,
state TEXT, request_digest TEXT, payload BLOB, receipt BLOB)`
			if _, err := db.ExecContext(t.Context(), schema); err != nil {
				t.Fatal(err)
			}
			ref := executor.WorkspaceResultRef{RepositoryCommonDir: filepath.Join(root, ".git"),
				Branch: "refs/heads/weft/lease/fixture", BaseCommit: strings.Repeat("a", 40), HeadCommit: strings.Repeat("b", 40)}
			op, err := adhoclease.NewOperation("workspace_snapshot", executor.SnapshotObservation{Ref: &ref})
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := json.Marshal(adhoclease.Receipt{Version: 1, OperationID: op.ID, RunID: "fixture",
				Attempt: 1, Generation: "1", Kind: op.Kind, Digest: op.Digest})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES (?, 'fixture', '1', '1', 'lease', ?, 'confirmed', ?, ?, ?)",
				op.ID, op.Kind, op.Digest, []byte(op.Payload), receipt); err != nil {
				t.Fatal(err)
			}
			if confirmed {
				if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('terminal', 'fixture', '1', '1', 'lease', 'fail', 'confirmed', '', ?, NULL)",
					`{"version":1,"kind":"fail","value":{"reason":"EXECUTION_TIMEOUT"}}`); err != nil {
					t.Fatal(err)
				}
			}
			output, err := inspectFixture(t, root)
			var report struct {
				Confirmed bool                      `json:"terminal_confirmed"`
				Terminal  *runInspectionTerminal    `json:"terminal"`
				Ref       *dispatch.ResultReference `json:"result_reference"`
			}
			if err != nil || json.Unmarshal([]byte(output), &report) != nil || report.Confirmed != confirmed ||
				(report.Terminal != nil) != confirmed || report.Ref == nil ||
				report.Ref.HeadCommit != ref.HeadCommit || report.Ref.ResultKind != executor.UncommittedSnapshotReason {
				t.Fatalf("historical snapshot inspection = %s, %v", output, err)
			}
		})
	}
}
