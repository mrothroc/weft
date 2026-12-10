//go:build darwin || linux

package processtest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func cliSignalRead(t *testing.T, dir, name string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil && len(data) != 0 {
			return strings.TrimSpace(string(data))
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("fixture did not publish %s", name)
	return ""
}

func cliSignalLive(t *testing.T, owned []execproc.ProcessIdentity) []execproc.ProcessIdentity {
	t.Helper()
	rows, err := (procidentity.ExecutionProbe{}).Census(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var live []execproc.ProcessIdentity
	for _, want := range owned {
		for _, row := range rows {
			if row.PID == want.PID && row.Birth == want.Birth && !row.Zombie {
				live = append(live, row)
			}
		}
	}
	return live
}

func TestSingleShotSIGINTProcessTree(t *testing.T) {
	dir := t.TempDir()
	binary, err := cliartifact.CLIExecutable()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "output")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	child := cliartifact.InOriginalCLIDir(exec.Command(binary, "-test.run=^TestSingleShotSignalHelper$"))
	// All child-owned t.TempDir roots are contained in this parent-owned root,
	// including when an actual process exit bypasses test cleanup.
	child.Env = append(os.Environ(), "WEFT_SS_SIGNAL_DIR="+dir, "TMPDIR="+dir)
	child.Stdout, child.Stderr = log, log
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- child.Wait() }()
	joined := false
	var owned []execproc.ProcessIdentity
	defer func() {
		if !joined {
			_ = child.Process.Kill()
			<-done
		}
		for _, row := range cliSignalLive(t, owned) {
			if row.PID > 1 {
				if err := syscall.Kill(row.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Error(err)
				}
			}
		}
	}()
	for _, name := range []string{"leader", "child", "grandchild"} {
		pid, err := strconv.Atoi(cliSignalRead(t, dir, name))
		if err != nil {
			t.Fatal(err)
		}
		identity, err := (procidentity.ExecutionProbe{}).Capture(t.Context(), pid)
		if err != nil {
			t.Fatal(err)
		}
		owned = append(owned, identity)
	}
	if owned[1].ParentPID != owned[0].PID || owned[2].ParentPID != owned[1].PID || owned[0].Group != owned[1].Group || owned[0].Group != owned[2].Group {
		t.Fatalf("fixture lacks a verified parent/child/grandchild group: %+v", owned)
	}
	if len(cliSignalLive(t, owned)) != 3 {
		t.Fatal("independent census did not detect the three live fixture identities")
	}
	workspace := cliSignalRead(t, dir, "workspace")
	if err := child.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		joined = true
	case <-time.After(15 * time.Second):
		t.Fatal("CLI did not join after SIGINT")
	}
	output, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if child.ProcessState.ExitCode() != 130 || cliTerminalCount(string(output)) != 1 || !strings.Contains(string(output), "outcome=interrupted exit_code=130") {
		t.Errorf("SIGINT terminal exit=%d output:\n%s", child.ProcessState.ExitCode(), output)
	}
	count, countErr := os.ReadFile(filepath.Join(dir, "terminal-count"))
	if countErr != nil || string(count) != "0" || !strings.Contains(string(output), "provider_terminal=none") {
		t.Errorf("preparation-free interruption submitted a terminal: count=%q error=%v", count, countErr)
	}
	if live := cliSignalLive(t, owned); len(live) != 0 {
		t.Errorf("fixture processes survive CLI SIGINT: %+v", live)
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(workspace), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	t.Logf("interrupted worktree record:\n%s", data)
	if record.Version != executor.WorktreeRecordVersion || record.ExternalEffect == nil || record.ExternalEffect.Status != "pending" || record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Errorf("retain-interrupted-recovery policy lost: %+v", record)
	}
	if _, err := os.Stat(filepath.Join(workspace, "dirty-fixture")); err != nil {
		t.Errorf("interrupted recovery workspace lost: %v", err)
	}
}
