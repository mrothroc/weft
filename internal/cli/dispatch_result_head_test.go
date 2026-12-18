package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestDispatchResultNamesRetainedHeadOnEscalation pins that an escalated ad hoc
// result reports the retained branch's head when the branch has commits beyond
// its base, including a weft snapshot commit, in both CLI output formats. The
// outcome and exit code must not change, and an unmoved branch reports no head.
func TestDispatchResultNamesRetainedHeadOnEscalation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		commit     string
		resultKind string
		status     string
		wantHead   bool
	}{
		{name: "committed", commit: "committed work", status: "partial", wantHead: true},
		{name: "uncommitted snapshot", commit: "snapshot work", resultKind: executor.UncommittedSnapshotReason, status: executor.UncommittedSnapshotReason, wantHead: true},
		{name: "no commits", status: "partial", wantHead: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, base, tip := retainedResultRepo(t, tc.name, tc.commit, tc.resultKind)
			const branch = "refs/heads/weft/lease/fixture"
			wantHead := ""
			if tc.wantHead {
				wantHead = tip
			}
			outcome := dispatch.DispatchOutcome{
				RunID: "fixture-run",
				Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{
					Kind: executor.TerminalReportEscalate, Attempted: true, Confirmed: true,
				}},
				Result: &dispatch.ResultReference{
					Kind: "git_branch", ResultKind: tc.resultKind,
					RepositoryLocator: repo, RefName: branch, BaseCommit: base, HeadCommit: "",
				},
			}
			cause := &executor.HandledRunError{Reason: "NO_EVALUATED_GATE_PASS"}

			var text bytes.Buffer
			textErr := renderDispatchOutcome(&text, outcome, cause)
			var exit *DispatchExitError
			if !errors.As(textErr, &exit) || exit.Outcome != "escalated" || exit.Code != 3 {
				t.Fatalf("text outcome changed: err=%v output=%s", textErr, text.String())
			}
			wantResult := fmt.Sprintf("result=%s repository=%q ref=%q base=%q head=%q\n", tc.status, repo, branch, base, wantHead)
			if !strings.Contains(text.String(), wantResult) {
				t.Fatalf("text result did not name retained head %q:\nwant %s\ngot:\n%s", wantHead, wantResult, text.String())
			}
			if !strings.Contains(text.String(), "outcome=escalated exit_code=3") {
				t.Fatalf("text outcome line changed:\n%s", text.String())
			}

			var raw bytes.Buffer
			jsonErr := renderDispatchJSON(&raw, outcome, cause)
			if !errors.As(jsonErr, &exit) || exit.Outcome != "escalated" || exit.Code != 3 {
				t.Fatalf("json outcome changed: err=%v output=%s", jsonErr, raw.String())
			}
			var payload struct {
				Outcome  string                    `json:"outcome"`
				ExitCode int                       `json:"exit_code"`
				Result   *dispatch.ResultReference `json:"result_reference"`
			}
			if err := json.Unmarshal(raw.Bytes(), &payload); err != nil {
				t.Fatalf("decode json result: %v\n%s", err, raw.String())
			}
			if payload.Outcome != "escalated" || payload.ExitCode != 3 || payload.Result == nil || payload.Result.HeadCommit != wantHead {
				t.Fatalf("json result = outcome=%q exit_code=%d head=%q, want escalated/3/%q:\n%s", payload.Outcome, payload.ExitCode, payload.Result.HeadCommit, wantHead, raw.String())
			}
		})
	}
}

func retainedResultRepo(t *testing.T, name, commit, resultKind string) (repo, base, tip string) {
	t.Helper()
	root := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.name", "Weft Test")
	run("config", "user.email", "weft-test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "base.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "base.txt")
	run("commit", "-q", "-m", "base")
	base = run("rev-parse", "HEAD")
	const branch = "weft/lease/fixture"
	if commit == "" {
		run("branch", branch, base)
		return filepath.Join(root, ".git"), base, base
	}
	run("checkout", "-q", "-b", branch)
	if err := os.WriteFile(filepath.Join(root, "result.txt"), []byte(name+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run("add", "result.txt")
	if resultKind == executor.UncommittedSnapshotReason {
		run("commit", "-q", "-m", name, "-m", "Weft-Result-Kind: uncommitted_snapshot/v1")
	} else {
		run("commit", "-q", "-m", name)
	}
	return filepath.Join(root, ".git"), base, run("rev-parse", "HEAD")
}
