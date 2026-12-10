// process_signal.go holds the neutral process-signalling + PID-file primitives
// shared by the top-level worker and scheduler command clusters. They used to
// live in daemon_ops.go alongside the (now retired) user-facing `daemon`
// command; retiring that command noun relocated them here so `weft scheduler
// status` (scheduler.go), `weft worker stop` (worker_stop.go), and the worker
// roster (worker_roster.go) keep a single shared implementation.
//
// The `.weft/daemon.pid` path is intentionally preserved: it is the internal
// scheduler PID artifact written by runSchedulerMode and read by
// `weft scheduler status`. The word "daemon" here is the internal component
// name, which survives the user-facing-noun retirement.
package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// sendSignalFn is the function used to send SIGTERM. Replaceable in tests.
var sendSignalFn = func(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Signal(syscall.SIGTERM)
}

// isProcessAliveFn checks whether a process with the given PID is running.
// Replaceable in tests.
var isProcessAliveFn = func(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// On Unix, Signal(0) checks for process existence without sending a signal.
	return proc.Signal(syscall.Signal(0)) == nil
}

// pidFilePath returns the path to the scheduler PID file (the internal
// `.weft/daemon.pid` artifact).
func pidFilePath() string {
	return filepath.Join(findProjectRoot(), ".weft", "daemon.pid")
}

// readPIDFile reads and parses the scheduler PID file.
// Returns the PID and nil error on success.
func readPIDFile(path string) (int, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, fmt.Errorf("daemon not running (no PID file)")
		}
		return 0, fmt.Errorf("reading PID file: %w", err)
	}
	pidStr := strings.TrimSpace(string(data))
	pid, err := strconv.Atoi(pidStr)
	if err != nil {
		return 0, fmt.Errorf("invalid PID in %s: %q", path, pidStr)
	}
	return pid, nil
}
