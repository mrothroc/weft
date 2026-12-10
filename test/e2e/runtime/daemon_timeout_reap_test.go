//go:build unix

package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestDaemonTimeoutReap proves the harness watchdog closes the orphan gap: when a
// package dies on `go test -timeout`, its test binary is killed WITHOUT running
// t.Cleanup (measured), so a daemon it spawned — and any grandchild that escaped
// into its own process group, the shape core/execproc gives engine children —
// is left behind. That orphan is what held the `make check` flock for 24 minutes.
//
// The inner package test/e2e/runtime/testdata/timeoutspawner reproduces exactly
// that: it runs through e2eutil.RunTests (so the harness watchdog is active),
// starts a daemon via StartInProcessGroup, which forks a grandchild into a fresh
// process group, records both pids, then blocks. This test drives it with a
// short -timeout, waits for the kill, and then asserts BOTH pids are gone. On
// failure it kills the recorded pids itself, so a red run leaves nothing behind.
//
// testdata/ is deliberately excluded from `go test ./...` and `go vet ./...`;
// the inner package is therefore never built by the ordinary suite and is only
// reachable through this test.
func TestDaemonTimeoutReap(t *testing.T) {
	root := e2eutil.FindRepoRoot()
	innerPkg := "./test/e2e/runtime/testdata/timeoutspawner"

	pidDir := t.TempDir()
	prefix := filepath.Join(pidDir, "timeoutspawner")
	marker := fmt.Sprintf("weft-e2e-timeoutspawner-%d", os.Getpid())

	cmd := exec.Command("go", "test", "-count=1", "-timeout=6s", "-run", "^TestSpawnsDaemonAndBlock$", innerPkg) // #nosec G204 -- fixed argv, repo-internal package.
	cmd.Dir = root
	cmd.Env = append(os.Environ(),
		"WEFT_E2E_SPAWNER_PIDS_FILE="+prefix,
		"WEFT_E2E_SPAWNER_MARKER="+marker,
	)
	out, err := cmd.CombinedOutput()
	t.Logf("inner `go test -timeout=6s %s` exited: err=%v\n%s", innerPkg, err, out)

	daemon := readPidFile(t, prefix+".daemon")
	grandchild := readPidFile(t, prefix+".grandchild")

	// The kill and the watchdog reap are asynchronous; poll a bounded window.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if !e2eutil.PidAlive(daemon) && !e2eutil.PidAlive(grandchild) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Survived: clean up the pids WE recorded so a red run leaves nothing, then
	// report. Daemon and grandchild are in different process groups, so each is
	// killed by its own pid's group; the recorded pids are the only targets.
	survivors := describeSurvivors(daemon, grandchild)
	killRecorded(daemon)
	killRecorded(grandchild)
	t.Fatalf("a daemon tree survived the inner package's `go test -timeout` kill:\n%s\n(no watchdog reaped it; the surviving group is what wedges make check's lock)", survivors)
}

// readPidFile reads a pid the inner package wrote, retrying briefly for the
// write to land, and fails the test if it never appears.
func readPidFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(b)))
			if convErr != nil {
				t.Fatalf("pid file %s is not an integer: %q", path, string(b))
			}
			return pid
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("pid file %s was never written; the inner spawner did not start", path)
	return 0
}

func describeSurvivors(pids ...int) string {
	table := ""
	if out, err := exec.Command("ps", "-axo", "pid=,ppid=,pgid=,command=").Output(); err == nil { // #nosec G204 -- fixed argv.
		table = string(out)
	}
	var b strings.Builder
	for _, pid := range pids {
		if !e2eutil.PidAlive(pid) {
			continue
		}
		line := "(not in ps table)"
		for _, l := range strings.Split(table, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), strconv.Itoa(pid)+" ") {
				line = strings.TrimSpace(l)
				break
			}
		}
		fmt.Fprintf(&b, "  pid %d alive: %s\n", pid, line)
	}
	return b.String()
}

// killRecorded SIGKILLs a recorded pid's whole process group (its pgid equals its
// pid for a StartInProcessGroup daemon) and the pid itself, guarding pgid > 1 so
// it can never signal this test's own group.
func killRecorded(pid int) {
	// Skip a pid that is already gone: its number may since have been reused
	// by an unrelated process, which this test must never signal.
	if pid <= 1 || !e2eutil.PidAlive(pid) {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
