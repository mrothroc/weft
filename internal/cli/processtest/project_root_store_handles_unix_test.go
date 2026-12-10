//go:build darwin || linux

package processtest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// requireMCPStoreHandleObservation is satisfied here: /proc or lsof provides
// the live handle observation.
func requireMCPStoreHandleObservation(*testing.T) {}

// assertMCPStoreHandles proves through the live process table that the MCP
// process holds no SQLite handle on the store. It needs /proc or lsof.
func assertMCPStoreHandles(t *testing.T, pid int, db string) {
	t.Helper()
	paths := []string{db, db + "-wal", db + "-shm"}
	var holders []string
	switch runtime.GOOS {
	case "linux":
		if _, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err != nil {
			t.Fatalf("cannot observe the live MCP process: %v", err)
		}
		holders = procHolders(paths)
	case "darwin":
		bin, err := exec.LookPath("lsof")
		if err != nil {
			bin = "/usr/sbin/lsof"
		}
		out, err := exec.CommandContext(t.Context(), bin, append([]string{"-nP", "-F", "pcn"}, paths...)...).Output()
		var exitErr *exec.ExitError
		if err != nil && (!errors.As(err, &exitErr) || exitErr.ExitCode() != 1) {
			t.Fatalf("observe SQLite handles: %v", err)
		}
		holders = lsofHolders(out)
	default:
		t.Fatalf("live SQLite handle observation unavailable on %s", runtime.GOOS)
	}
	if len(holders) != 0 {
		t.Errorf("MCP left live SQLite handles: %s", strings.Join(holders, "; "))
	}
	t.Logf("live SQLite holders=%d", len(holders))
}
