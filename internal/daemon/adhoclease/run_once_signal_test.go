//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/procidentity"
)

type signalEvidence struct {
	Workspace   string
	Processes   []execproc.ProcessIdentity
	Reason      string
	Reports     int
	Policy      string
	Disposition string
}

func writeSignalEvidence(t *testing.T, dir *os.Root, name string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}
func TestAdhocSignalProcessHelper(t *testing.T) {
	path := os.Getenv("WEFT_ADHOC_SIGNAL_DIR")
	if path == "" {
		t.Skip("subprocess entry only")
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	r := newLifecycleRun(t)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	result := r.start(ctx)
	ws := lifecycleReady(t, r)
	owned := waitOwnedTree(t, r)
	writeSignalEvidence(t, dir, "ready.json", signalEvidence{Workspace: ws.RootDir, Processes: owned})
	got := lifecycleJoined(t, r, result)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("SIGINT did not interrupt: %v", got.err)
	}
	// Parent inspects the current recovery record before releasing this helper.
	recordBytes, err := os.ReadFile(filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(recordBytes, &record); err != nil {
		t.Fatal(err)
	}
	t.Logf("interrupted worktree record:\n%s", recordBytes)
	if record.Version != executor.WorktreeRecordVersion || record.ExternalEffect == nil || record.ExternalEffect.Status != "pending" || record.RunID != r.g.Run.RunID {
		t.Fatal("retention lost observed run binding")
	}
	writeSignalEvidence(t, dir, "done.json", signalEvidence{Workspace: ws.RootDir, Processes: owned, Reason: got.err.Error(), Reports: terminalRows(t, r), Policy: "retain-interrupted-recovery", Disposition: record.RecoveryDisposition})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := dir.Stat("release"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("parent inspection did not release helper")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
func readSignalEvidence(t *testing.T, dir *os.Root, name string) signalEvidence {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		raw, err := readRootBytes(dir, name)
		if err == nil {
			var v signalEvidence
			if json.Unmarshal(raw, &v) == nil {
				return v
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("helper did not publish %s", name)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
func TestAdhocSIGINTProcessTree(t *testing.T) {
	root := t.TempDir()
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// #nosec G702 -- re-exec this go-test-built binary with fixed argv, without a shell.
	cmd := exec.Command(binary, "-test.run=^TestAdhocSignalProcessHelper$", "-test.v")
	cmd.Env = append(os.Environ(), "WEFT_ADHOC_SIGNAL_DIR="+root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	log, err := dir.OpenFile("helper.log", os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd.Stdout = log
	cmd.Stderr = log
	defer func() {
		raw, _ := readRootBytes(dir, "helper.log")
		t.Logf("SIGINT helper subprocess evidence:\n%s", raw)
	}()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	identity, err := procidentity.Capture(t.Context(), cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal(err)
	}
	waited := false
	var owned []execproc.ProcessIdentity
	defer func() {
		cleanupOwnedProcesses(t, owned)
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		live, err := procidentity.Probe(cmd.Process.Pid)
		if err == nil && identity.Matches(live) {
			t.Errorf("helper PID %d survives", cmd.Process.Pid)
		} else {
			t.Logf("helper PID %d: reaped", cmd.Process.Pid)
		}
	}()
	ready := readSignalEvidence(t, dir, "ready.json")
	owned = ready.Processes
	if len(owned) < 3 {
		t.Fatal("SIGINT census has no independent parent/child/grandchild positive control")
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	done := readSignalEvidence(t, dir, "done.json")
	if done.Policy != "retain-interrupted-recovery" || done.Disposition != executor.WorktreeRecoveryUnsettled || done.Workspace != ready.Workspace {
		t.Fatalf("wrong named retention evidence: %+v", done)
	}
	if _, err := os.Stat(done.Workspace); err != nil {
		t.Fatalf("documented recovery workspace missing: %v", err)
	}
	assertOwnedGone(t, owned)
	writeSignalEvidence(t, dir, "release", true)
	if err := cmd.Wait(); err != nil {
		raw, _ := readRootBytes(dir, "helper.log")
		t.Fatalf("SIGINT helper: %v\n%s", err, raw)
	}
	waited = true
	if _, err := os.Stat(done.Workspace); !os.IsNotExist(err) {
		t.Fatal("fixture cleanup did not remove retained workspace")
	}
}

// Independent cleanup never trusts a recycled PID or signals an unrelated group.
func cleanupOwnedProcesses(t *testing.T, owned []execproc.ProcessIdentity) {
	t.Helper()
	census, err := (procidentity.ExecutionProbe{}).Census(context.Background())
	if err != nil {
		t.Error(err)
		return
	}
	for _, want := range owned {
		for _, live := range census {
			if live.PID == want.PID && live.Birth == want.Birth && !live.Zombie {
				if live.PID <= 1 {
					t.Error("unsafe fixture PID")
					continue
				}
				if err := syscall.Kill(live.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
					t.Error(err)
				}
				t.Logf("cleaned surviving fixture PID %d birth %s", live.PID, live.Birth)
			}
		}
	}
}

func readRootBytes(dir *os.Root, name string) ([]byte, error) {
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(f)
	return raw, errors.Join(err, f.Close())
}
