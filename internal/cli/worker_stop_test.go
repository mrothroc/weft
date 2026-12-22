package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// These tests exercise the REAL identity probe (internal/procidentity, shared with
// `weft worker list`) and REAL terminate path (Linux pidfd, darwin kill-by-PID)
// against REAL child processes, asserting observable process liveness rather than
// intercepted signals — so the actual OS identity mechanism that defeats PID reuse
// is what gets verified.

func withTempRegistry(t *testing.T) *runtimeregistry.Registry {
	t.Helper()
	base := filepath.Join(t.TempDir(), "runtime", "workers")
	reg, err := runtimeregistry.NewAt(base)
	if err != nil {
		t.Fatalf("NewAt: %v", err)
	}
	prev := newRuntimeRegistryForCLI
	newRuntimeRegistryForCLI = func(runtimepath.Inputs) (*runtimeregistry.Registry, error) { return reg, nil }
	t.Cleanup(func() { newRuntimeRegistryForCLI = prev })
	return reg
}

func spawnSleeper(t *testing.T) *exec.Cmd {
	t.Helper()
	c := exec.Command("sleep", "300")
	if err := c.Start(); err != nil {
		t.Fatalf("start sleeper: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_, _ = c.Process.Wait()
	})
	return c
}

func isAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// waitExit reaps c and confirms it terminates within d (SIGTERM makes sleep exit
// with an error, which is expected).
func waitExit(t *testing.T, c *exec.Cmd, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { _, _ = c.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("child pid %d did not exit within %v", c.Process.Pid, d)
	}
}

func registerChild(t *testing.T, reg *runtimeregistry.Registry, id string, pid int) {
	t.Helper()
	// Stamp the entry from the SAME probe `weft worker stop` verifies against, so a
	// genuine pool member matches exactly.
	live, err := procidentity.Probe(pid)
	if err != nil {
		t.Fatalf("procidentity.Probe(%d): %v", pid, err)
	}
	e := runtimeregistry.Entry{
		WorkerID:  id,
		PID:       pid,
		StartedAt: live.StartedAt,
		Exe:       live.Exe,
		Mode:      runtimeregistry.ModeHeadless,
	}
	if err := reg.Write(e); err != nil {
		t.Fatalf("Write entry %q: %v", id, err)
	}
}

func runStop(t *testing.T, args []string, all bool) string {
	t.Helper()
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	if err := runWorkerStop(cmd, args, all, testRuntimeInputs()); err != nil {
		t.Fatalf("runWorkerStop(%v, all=%v): %v", args, all, err)
	}
	return buf.String()
}

// TestWorkerStop_PIDReuseNotSignalled is the core acceptance test: a registry entry
// whose PID is now held by an UNRELATED process (recorded start time no longer
// matches) must NOT be signalled. The unrelated process survives untouched and the
// stale entry is pruned.
func TestWorkerStop_PIDReuseNotSignalled(t *testing.T) {
	reg := withTempRegistry(t)
	unrelated := spawnSleeper(t)
	pid := unrelated.Process.Pid

	// Probe the live process so the stale entry can share its EXE — forcing the
	// kernel start time to be the sole discriminator (the realistic case: the same
	// binary recycled the PID). The recorded start time belongs to a DIFFERENT,
	// long-dead process, so identity must still reject it.
	live, err := procidentity.Probe(pid)
	if err != nil {
		t.Fatalf("procidentity.Probe(%d): %v", pid, err)
	}
	stale := runtimeregistry.Entry{
		WorkerID:  "worker-reused",
		PID:       pid,
		StartedAt: time.Now().Add(-time.Hour),
		Exe:       live.Exe,
		Mode:      runtimeregistry.ModeHeadless,
	}
	if err := reg.Write(stale); err != nil {
		t.Fatalf("Write stale entry: %v", err)
	}

	out := runStop(t, []string{"worker-reused"}, false)

	// Give any (erroneous) signal a moment to land, then assert the unrelated
	// process is STILL ALIVE — it was never signalled.
	time.Sleep(150 * time.Millisecond)
	if !isAlive(pid) {
		t.Fatalf("PID-reuse safety violated: unrelated process pid %d was signalled/killed", pid)
	}
	if _, err := reg.Read("worker-reused"); !os.IsNotExist(err) {
		t.Fatalf("stale entry not pruned: Read err = %v", err)
	}
	if !strings.Contains(out, "pid reused") {
		t.Fatalf("unexpected output: %q", out)
	}
}

// TestWorkerStop_AllReapsPool starts a real pool and asserts `stop --all` reaps
// every genuine member.
func TestWorkerStop_AllReapsPool(t *testing.T) {
	reg := withTempRegistry(t)
	children := make([]*exec.Cmd, 0, 3)
	for i := 0; i < 3; i++ {
		c := spawnSleeper(t)
		registerChild(t, reg, fmt.Sprintf("worker-pool-%d", i), c.Process.Pid)
		children = append(children, c)
	}

	// Stop may prune an entry, so keep what was registered for the failure report.
	registered, err := reg.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	out := runStop(t, nil, true)

	for _, c := range children {
		done := make(chan struct{})
		go func() { _, _ = c.Process.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			// Report what stop decided and what the probe sees now: the verdict,
			// not the timeout, says why a live pool member was not reaped.
			live, probeErr := procidentity.Probe(c.Process.Pid)
			var want runtimeregistry.Entry
			for _, e := range registered {
				if e.PID == c.Process.Pid {
					want = e
				}
			}
			t.Fatalf("child pid %d did not exit within 5s; stop output %q; live identity started_at=%s exe=%q (probe error %v); registered started_at=%s exe=%q",
				c.Process.Pid, out, live.StartedAt, live.Exe, probeErr, want.StartedAt, want.Exe)
		}
	}
	if got := strings.Count(out, "stopping worker"); got != 3 {
		t.Fatalf("expected 3 workers stopped, output: %q", out)
	}
}

// TestWorkerStop_DeadPIDPruned covers a registry entry for a PID whose process
// has definitively exited. The shared procidentity probe now distinguishes "gone"
// (kill(pid,0)==ESRCH / pidfd_open ESRCH) from "unreadable", so stop PRUNES the
// stale runtime-registry entry instead of leaking it — the accumulation this
// task fixes. The assertion is on the prune (robust to a rare PID reuse, which
// would still prune via VerdictMismatch); the injected-verdict test below pins
// the exact VerdictGone message deterministically.
func TestWorkerStop_DeadPIDPruned(t *testing.T) {
	reg := withTempRegistry(t)
	c := exec.Command("sleep", "0.05")
	if err := c.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	pid := c.Process.Pid
	if err := c.Wait(); err != nil {
		t.Fatalf("wait: %v", err)
	}
	time.Sleep(50 * time.Millisecond)

	e := runtimeregistry.Entry{
		WorkerID:  "worker-dead",
		PID:       pid,
		StartedAt: time.Now().Add(-time.Minute),
		Mode:      runtimeregistry.ModeHeadless,
	}
	if err := reg.Write(e); err != nil {
		t.Fatalf("Write: %v", err)
	}

	out := runStop(t, []string{"worker-dead"}, false)
	if !strings.Contains(out, "no longer running") || !strings.Contains(out, "pruned stale entry") {
		t.Fatalf("expected a prune message, got: %q", out)
	}
	if _, err := reg.Read("worker-dead"); !os.IsNotExist(err) {
		t.Fatalf("dead entry was not pruned: Read err = %v", err)
	}
}

// TestWorkerStop_GoneVerdictPrunes pins the VerdictGone branch of stopOne
// deterministically (no dependence on a real dead PID): a Gone verdict signals
// nothing and prunes the entry with the "process gone" message.
func TestWorkerStop_GoneVerdictPrunes(t *testing.T) {
	reg := withTempRegistry(t)
	e := runtimeregistry.Entry{
		WorkerID:  "worker-gone",
		PID:       4242,
		StartedAt: time.Now(),
		Mode:      runtimeregistry.ModeHeadless,
	}
	if err := reg.Write(e); err != nil {
		t.Fatalf("Write: %v", err)
	}
	prev := stopTerminateFn
	stopTerminateFn = func(runtimeregistry.Entry) (runtimeregistry.Verdict, bool, error) {
		return runtimeregistry.VerdictGone, false, nil
	}
	t.Cleanup(func() { stopTerminateFn = prev })

	out := runStop(t, []string{"worker-gone"}, false)
	if !strings.Contains(out, "process gone") || !strings.Contains(out, "pruned stale entry") {
		t.Fatalf("unexpected output: %q", out)
	}
	if _, err := reg.Read("worker-gone"); !os.IsNotExist(err) {
		t.Fatalf("gone entry not pruned: Read err = %v", err)
	}
}

// TestWorkerStop_CannotVerifyNoPrune: an ambiguous (non-not-found) probe error must
// neither signal nor prune. Injects stopTerminateFn to force the uncertain-error path.
func TestWorkerStop_CannotVerifyNoPrune(t *testing.T) {
	reg := withTempRegistry(t)
	e := runtimeregistry.Entry{
		WorkerID:  "worker-ambiguous",
		PID:       999999,
		StartedAt: time.Now(),
		Mode:      runtimeregistry.ModeHeadless,
	}
	if err := reg.Write(e); err != nil {
		t.Fatalf("Write: %v", err)
	}
	prev := stopTerminateFn
	stopTerminateFn = func(runtimeregistry.Entry) (runtimeregistry.Verdict, bool, error) {
		return runtimeregistry.VerdictUncertain, false, errors.New("boom: transient probe failure")
	}
	t.Cleanup(func() { stopTerminateFn = prev })

	out := runStop(t, []string{"worker-ambiguous"}, false)
	if !strings.Contains(out, "cannot verify") {
		t.Fatalf("unexpected output: %q", out)
	}
	if _, err := reg.Read("worker-ambiguous"); err != nil {
		t.Fatalf("entry wrongly pruned on ambiguous error: %v", err)
	}
}

func TestWorkerStop_UsageErrors(t *testing.T) {
	withTempRegistry(t)
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	if err := runWorkerStop(cmd, []string{"id"}, true, testRuntimeInputs()); err == nil {
		t.Fatal("expected error for id + --all")
	}
	if err := runWorkerStop(cmd, nil, false, testRuntimeInputs()); err == nil {
		t.Fatal("expected error for neither id nor --all")
	}
}

func TestWorkerStop_UnknownWorker(t *testing.T) {
	withTempRegistry(t)
	cmd := &cobra.Command{}
	cmd.SetOut(&bytes.Buffer{})
	err := runWorkerStop(cmd, []string{"no-such-worker"}, false, testRuntimeInputs())
	if err == nil || !strings.Contains(err.Error(), "unknown local worker") {
		t.Fatalf("expected unknown-worker error, got %v", err)
	}
}

// TestWorkerStop_AllEmptyRegistry: --all with no workers is a clean no-op.
func TestWorkerStop_AllEmptyRegistry(t *testing.T) {
	withTempRegistry(t)
	out := runStop(t, nil, true)
	if !strings.Contains(out, "no local workers") {
		t.Fatalf("unexpected output: %q", out)
	}
}
