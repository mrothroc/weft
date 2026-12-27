//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/clifixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocTimeoutIsARunDeadline(t *testing.T) {
	const workflow = `process: {name: deadline}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: second, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [second]}
 - {from: second, to: [done]}
`
	log := filepath.Join(t.TempDir(), "turns")
	work := log + ".cwd"
	// Each turn fits separately. Together they exceed the wall-clock budget.
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
pwd -P > %q
echo $$ >> %q
sleep 10
echo done >> %q
echo $$ >> result.txt
git add result.txt
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false -c maintenance.auto=false commit -qm turn
`, work, log, log) + executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))
	root, _ := adhocPromptSourceFixture(t, script)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	clifixture.SettingsWrite(t, filepath.Join(root, ".weft", "process.yaml"), workflow)
	clifixture.SettingsWrite(t, filepath.Join(root, ".weft", "project-root"), "")
	layout, err := runtimepath.Capture().Layout()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tasksDispatchCmd.SetOut(&buf)
	tasksDispatchCmd.SetContext(execproc.WithProcessIdentityProbe(t.Context(), deadlineProbe{}))
	tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--timeout", "15s", "--prompt", "Commit a change.", "--executor", "fixture", "--root", root, "--output-format", "json"})
	start := time.Now()
	err = tasksDispatchCmd.Execute()
	out := buf.Bytes()
	elapsed := time.Since(start)
	turns, _ := os.ReadFile(log)
	fields := strings.Fields(string(turns))
	var terminal struct {
		Run      string `json:"run_id"`
		Outcome  string
		Code     int    `json:"exit_code"`
		Reason   string `json:"reason_code"`
		Provider string `json:"provider_terminal"`
		Kind     string `json:"report_kind"`
	}
	var exit *cli.DispatchExitError
	if json.Unmarshal(out, &terminal) != nil || !errors.As(err, &exit) || exit.Code != 5 ||
		terminal.Run == "" || terminal.Code != 5 || terminal.Outcome != "run_timeout" || terminal.Reason != "RUN_TIMEOUT" ||
		terminal.Provider != "confirmed" || terminal.Kind != "fail" ||
		len(fields) != 3 || fields[1] != "done" || elapsed < 15*time.Second || elapsed >= 20*time.Second {
		t.Fatalf("after %v turns=%q want run_timeout during second stage: %v %s", elapsed, turns, err, out)
	}
	for _, s := range []string{fields[0], fields[2]} {
		pid, e := strconv.Atoi(s)
		if e != nil || pid <= 1 || !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			t.Fatalf("engine group %s not gone", s)
		}
	}
	view, err := dispatch.ReadRunOutcome(layout, root, root, terminal.Run, nil)
	if err != nil || view == nil || view.Outcome != terminal.Outcome || view.Code != terminal.Code ||
		view.Diagnostic == nil || view.Diagnostic.ReasonCode != terminal.Reason {
		t.Fatalf("stored terminal: %+v %v", view, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var state string
	var drained int
	err = db.QueryRow(`SELECT g.state, count(*) FROM adhoc_grants g
 JOIN adhoc_execution_drains d USING(lease_token)
 WHERE g.run_id=? AND d.phase='drained' GROUP BY g.state`, terminal.Run).Scan(&state, &drained)
	if err != nil || !adhoclease.GrantReleased(state) || drained != 2 {
		t.Fatalf("grant=%s drained=%d err=%v", state, drained, err)
	}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.Flags().String("root", root, "")
	cmd.Flags().Int("walk-limit", 100000, "")
	buf.Reset()
	cmd.SetOut(&buf)
	err = cli.ListRecoveryForTest(testaccess.New(), cmd, runtimepath.CaptureProcess())
	raw := buf.Bytes()
	var list struct{ Entries []cli.RecoveryEntryForTest }
	cwd, _ := os.ReadFile(work)
	if err != nil || json.Unmarshal(raw, &list) != nil || len(list.Entries) != 1 {
		t.Fatalf("recovery: %v %s", err, raw)
	}
	entry := list.Entries[0]
	if entry.RunID != terminal.Run || entry.WorkspaceID == "" || entry.Branch == "" || entry.Root != strings.TrimSpace(string(cwd)) || entry.Disposition != "inspection-only" || entry.Reclaimable || entry.RecordDigest == "" || entry.InventoryStatus != "complete" || entry.EffectStatus != "unchanged" {
		t.Fatalf("unexpected recovery: %s", raw)
	}
	if data, err := os.ReadFile(filepath.Join(entry.Root, "result.txt")); err != nil || strings.TrimSpace(string(data)) != fields[0] {
		t.Fatalf("retained first stage result %q: %v", data, err)
	}
	for _, pattern := range []string{
		filepath.Join(layout.AdhocEffectLocks(), "*.lock"),
		filepath.Join(layout.Root, "run-outcomes", "*", "*.lock"),
		filepath.Join(root, ".git", "weft-record-"+entry.WorkspaceID+".lock"),
		filepath.Join(root, ".git", "weft-worktree.lock"),
	} {
		paths, e := filepath.Glob(pattern)
		if e != nil || len(paths) == 0 {
			t.Fatalf("lock %s: %v", pattern, e)
		}
		for _, path := range paths {
			file, e := os.OpenFile(path, os.O_RDWR, 0)
			if e != nil {
				t.Fatal(e)
			}
			e = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
			if err := errors.Join(e, file.Close()); err != nil {
				t.Fatalf("lock %s: %v", path, err)
			}
		}
	}
}

// Limit the test census to the fixture leader. The test checks the entire
// OS group independently after dispatch, including the sleeping child.
type deadlineProbe struct{}

func (deadlineProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	group, err := syscall.Getpgid(pid)
	return execproc.ProcessIdentity{PID: pid, Group: group, Birth: "deadline fixture"}, err
}

func (deadlineProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok {
		return nil, errors.New("fixture census lacks leader")
	}
	err := syscall.Kill(scope.Leader.PID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{scope.Leader}, nil
}
