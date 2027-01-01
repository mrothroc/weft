//go:build darwin || linux

package unifieddispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func ownedProcesses(t *testing.T, root int, known []execproc.ProcessIdentity) []execproc.ProcessIdentity {
	t.Helper()
	rows, err := (procidentity.ExecutionProbe{}).Census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	parents := map[int]bool{root: true}
	byPID := map[int]execproc.ProcessIdentity{}
	for _, id := range known {
		parents[id.PID] = true
		byPID[id.PID] = id
	}
	for changed := true; changed; {
		changed = false
		for _, row := range rows {
			if parents[row.ParentPID] && !parents[row.PID] {
				parents[row.PID] = true
				changed = true
			}
		}
	}
	for _, row := range rows {
		if row.PID != root && parents[row.PID] {
			if before, ok := byPID[row.PID]; !ok || before.Birth == row.Birth {
				byPID[row.PID] = row
			}
		}
	}
	result := make([]execproc.ProcessIdentity, 0, len(byPID))
	for _, id := range byPID {
		result = append(result, id)
	}
	return result
}
func processesGone(t *testing.T, owned []execproc.ProcessIdentity) bool {
	t.Helper()
	rows, err := (procidentity.ExecutionProbe{}).Census(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range owned {
		for _, row := range rows {
			if want.PID == row.PID && want.Birth == row.Birth {
				return false
			}
		}
	}
	return true
}
func cleanupProcesses(t *testing.T, owned []execproc.ProcessIdentity) {
	t.Helper()
	for _, id := range owned {
		if err := (procidentity.ExecutionProbe{}).SignalOwned(context.Background(), id); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Logf("identity-bound hygiene: %v", err)
		}
	}
	e2eutil.WorkerConcurrencyWait(t, "fixture-owned process census did not retire", func() bool { return processesGone(t, owned) })
}
func shippedSIGINT(t *testing.T, binaries tools) {
	f := newFixture(t, binaries, "30s")
	before := f.receiveBaseline()
	task := f.task("interrupt in first work state")
	run := f.start("tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--model", "fixture-model", "--root", f.pub.Env.Root)
	entry := f.next()
	if entry.State != "working" || entry.Phase != "entered" {
		t.Fatalf("first work entry %+v", entry)
	}
	f.release(entry)
	committed := f.next()
	if committed.State != "working" || committed.Phase != "committed" {
		t.Fatalf("first committed state %+v", committed)
	}
	owned := ownedProcesses(t, run.cmd.Process.Pid, nil)
	found := false
	for _, id := range owned {
		if id.PID == committed.PID && id.Birth != "" {
			found = true
		}
	}
	if !found || processesGone(t, owned) {
		t.Fatal("live engine census positive control failed")
	}
	t.Cleanup(func() { cleanupProcesses(t, owned) })
	if err := run.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	out, stderr, code := run.wait(t)
	if code != 130 || strings.Count(out, "outcome=interrupted") != 1 || strings.Contains(out, "outcome=completed") || strings.Count(out, "provider_terminal=none") != 1 {
		t.Fatalf("typed interrupted outcome exit=%d\n%s\n%s", code, out, stderr)
	}
	if err := syscall.Kill(committed.PID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("engine PID survived caller return: kill(0)=%v", err)
	}
	if !processesGone(t, owned) {
		t.Fatal("owned descendants remain after SIGINT return")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(committed.CWD), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(raw, &record); err != nil || "refs/heads/"+record.Branch != committed.Branch || record.TaskID != task || !strings.Contains(out, fmt.Sprintf("run=%q", record.RunID)) {
		t.Fatalf("interrupted run/branch record mismatch: %+v %v", record, err)
	}
	// SIGINT interrupts the first observation before delivery. The commit
	// remains inspectable in the private tree, with the source ref at base.
	if !record.PrivateStore || record.ExternalEffect == nil || record.ExternalEffect.Status != "pending" ||
		record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Fatalf("missing interrupted private workspace evidence: %+v", record)
	}
	if got := f.pub.Git("-C", committed.CWD, "rev-parse", "--verify", committed.Branch); got != committed.Head {
		t.Fatalf("interrupted private branch=%s want=%s", got, committed.Head)
	}
	if got := f.pub.Git("rev-parse", "--verify", committed.Branch); got != f.base {
		t.Fatalf("interrupted source branch=%s want=%s", got, f.base)
	}
	if got := len(f.barrier.Snapshot()); got != 2 {
		t.Fatalf("engine advanced after first-state interruption: %d", got)
	}
	var terminals int
	query := "SELECT count(*) FROM adhoc_operations WHERE kind IN ('complete','fail','escalate')"
	// The host authority lives in daemon.db; keep this separate reopened read alive
	// through all native sender EOFs so return does not hide a late submission.
	db := openDaemonDB(t, f)
	if err := db.QueryRow(query).Scan(&terminals); err != nil {
		t.Fatal(err)
	}
	if terminals != 0 {
		t.Fatalf("terminal report on caller interruption=%d", terminals)
	}
	waitRelayJoined(t, f)
	var after int
	if err := db.QueryRow(query).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != terminals {
		t.Fatalf("terminal report after CLI return: before=%d after=%d", terminals, after)
	}
	f.assertRemote(before)
}
func waitRelayJoined(t *testing.T, f *fixture) {
	t.Helper()
	e2eutil.WorkerConcurrencyWait(t, "native relay senders did not join", func() bool {
		dirs, err := os.ReadDir(f.spool)
		if err != nil {
			t.Fatal(err)
		}
		if len(dirs) == 0 {
			return false
		}
		for _, dir := range dirs {
			if _, err := os.Stat(f.spool + "/" + dir.Name() + "/joined"); os.IsNotExist(err) {
				return false
			} else if err != nil {
				t.Fatal(err)
			}
		}
		return true
	})
}
