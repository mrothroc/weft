//go:build unix

package publication

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const hostLifetimeProbeEnv = "WEFT_PUBLICATION_HOST_LIFETIME_PROBE"

// TestPublicationHostLifetimeProbe is the killed test process of
// TestPublicationHostEndsWithItsTestProcess. It starts a hosting fixture through
// the shared runner, reports ready and waits to be killed.
func TestPublicationHostLifetimeProbe(t *testing.T) {
	dir := os.Getenv(hostLifetimeProbeEnv)
	if dir == "" {
		return
	}
	e2eutil.NewPublicationHost(t)
	e2eutil.WritePublicationFixture(t, filepath.Join(dir, "ready"), strconv.Itoa(os.Getpid()), 0600)
	<-t.Context().Done()
}

// A go test -timeout panic or a killed test binary runs no t.Cleanup. The
// hosting fixture it started must still end, not be reparented and left
// serving: no process of this test binary may survive its test process.
func TestPublicationHostEndsWithItsTestProcess(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if binary, err = filepath.EvalSymlinks(binary); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	child := exec.Command(binary, "-test.run=^TestPublicationHostLifetimeProbe$", "-test.count=1")
	child.Env = append(os.Environ(), hostLifetimeProbeEnv+"="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	bound := 30 * time.Second
	if deadline, ok := t.Deadline(); ok && time.Until(deadline)/2 < bound {
		bound = time.Until(deadline) / 2
	}
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	ready := filepath.Join(dir, "ready")
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("probe never started its hosting fixture within %s", bound)
		case <-time.After(20 * time.Millisecond):
		}
	}
	// Positive control: the census sees the probe's hosting fixture while the
	// probe lives, so an empty census later is evidence, not blindness.
	if survivors := binaryProcesses(t, binary, child.Process.Pid); len(survivors) == 0 {
		t.Fatal("census did not observe the live hosting fixture")
	}
	if err := child.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()
	for {
		survivors := binaryProcesses(t, binary, child.Process.Pid)
		if len(survivors) == 0 {
			t.Log("no process of the test binary survived its killed test process")
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("processes of the test binary outlived their test process: %v", survivors)
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// binaryProcesses lists, from one complete native census, live processes whose
// executable is binary, other than this process, its own children (its harness
// watchdog runs the same binary) and the probe itself.
func binaryProcesses(t *testing.T, binary string, probe int) []int {
	t.Helper()
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatalf("process census: %v", err)
	}
	var found []int
	for _, row := range table.Processes {
		pid := row.Process.PID
		if pid == os.Getpid() || pid == probe || row.Process.ParentPID == os.Getpid() || row.ReadError != nil {
			continue
		}
		if exe, err := filepath.EvalSymlinks(row.Identity.Exe); err == nil && exe == binary {
			found = append(found, pid)
		}
	}
	return found
}
