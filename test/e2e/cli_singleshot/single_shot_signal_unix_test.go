//go:build darwin || linux

package cli_singleshot

import (
	"context"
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

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/procidentity"
)

func singleShotLive(t *testing.T, owned []execproc.ProcessIdentity) []execproc.ProcessIdentity {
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
func singleShotOwnedByCLI(t *testing.T, pid int, known []execproc.ProcessIdentity) []execproc.ProcessIdentity {
	t.Helper()
	rows, err := (procidentity.ExecutionProbe{}).Census(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	owned := map[int]bool{pid: true}
	for _, row := range known {
		owned[row.PID] = true
	}
	for changed := true; changed; {
		changed = false
		for _, row := range rows {
			if owned[row.ParentPID] && !owned[row.PID] {
				owned[row.PID] = true
				changed = true
			}
		}
	}
	identities := map[int]execproc.ProcessIdentity{}
	for _, row := range known {
		identities[row.PID] = row
	}
	for _, row := range rows {
		if owned[row.PID] && row.PID != pid {
			identities[row.PID] = row
		}
	}
	all := make([]execproc.ProcessIdentity, 0, len(identities))
	for _, row := range identities {
		all = append(all, row)
	}
	return all
}

func singleShotWaitFile(t *testing.T, path string) string {
	t.Helper()
	value, err := singleShotWaitWitness(t.Context(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func singleShotWaitWitness(ctx context.Context, path string, done <-chan struct{}) (string, error) {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-done:
			return "", fmt.Errorf("foreground CLI exited before observing %s", filepath.Base(path))
		default:
		}
		raw, err := os.ReadFile(path)
		if err == nil && len(raw) > 0 {
			if value := strings.TrimSpace(string(raw)); value != "" {
				return value, nil
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		select {
		case <-done:
			return "", fmt.Errorf("foreground CLI exited before observing %s", filepath.Base(path))
		case <-ctx.Done():
			return "", ctx.Err()
		case <-deadline.C:
			return "", fmt.Errorf("fixture did not publish %s", path)
		case <-poll.C:
		}
	}
}
func TestCLISingleShotSIGINT(t *testing.T) {
	f := newSingleShotFixture(t, true)
	f.captureProvider(t)
	reads := f.credentialWitness(t)
	f.env = append(f.env, "SS_SIGNAL=yes")
	filePath := filepath.Join(f.evidence, "output")
	file, err := os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	cmd := f.command(t, f.dispatchArgs()...)
	cmd.Stdout = file
	cmd.Stderr = file
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	joined := false
	var owned []execproc.ProcessIdentity
	defer func() {
		owned = singleShotOwnedByCLI(t, cmd.Process.Pid, owned)
		if !joined {
			_ = cmd.Process.Kill()
			<-done
		}
		for _, row := range singleShotLive(t, owned) {
			if row.PID > 1 {
				if err := syscall.Kill(row.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Error(err)
				}
			}
		}
		deadline := time.Now().Add(time.Second)
		for len(singleShotLive(t, owned)) != 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if live := singleShotLive(t, owned); len(live) != 0 {
			t.Errorf("owned cleanup did not settle: %+v", live)
		}
	}()
	for _, name := range []string{"leader", "child", "grandchild"} {
		pid, err := strconv.Atoi(singleShotWaitFile(t, filepath.Join(f.evidence, name)))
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
		t.Fatalf("invalid fixture process topology: %+v", owned)
	}
	if len(singleShotLive(t, owned)) != 3 {
		t.Fatal("census cannot detect live fixture positive control")
	}
	owned = singleShotOwnedByCLI(t, cmd.Process.Pid, owned)
	workspace := singleShotWaitFile(t, filepath.Join(f.evidence, "roots"))
	if workspace == f.root {
		t.Fatal("engine entered live source checkout")
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		joined = true
	case <-time.After(15 * time.Second):
		t.Fatal("SIGINT CLI did not join")
	}
	raw, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if cmd.ProcessState.ExitCode() != 130 {
		t.Errorf("SIGINT exit=%d output:\n%s", cmd.ProcessState.ExitCode(), raw)
	}
	singleShotTerminal(t, string(raw), 130, "interrupted")
	if live := singleShotLive(t, owned); len(live) != 0 {
		t.Errorf("fixture descendants survive: %+v", live)
	}
	if reads.Load() != 0 {
		t.Errorf("SIGINT invocation read credentials %d times", reads.Load())
	}
	f.assertNoPool(t)
	recordBytes, err := os.ReadFile(filepath.Join(filepath.Dir(workspace), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(recordBytes, &record); err != nil {
		t.Fatal(err)
	}
	t.Logf("interrupted worktree record:\n%s", recordBytes)
	if record.Version != executor.WorktreeRecordVersion || record.ExternalEffect == nil || record.ExternalEffect.Status != "pending" || record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		t.Errorf("retain-interrupted-recovery record lost: %+v", record)
	}
	if _, err := os.Stat(filepath.Join(workspace, "dirty-fixture")); err != nil {
		t.Errorf("dirty recovery material lost: %v", err)
	}
	if strings.Contains(string(raw), "result=validated") {
		t.Error("interruption claimed delivered result")
	}
}
