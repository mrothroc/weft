//go:build !darwin && !linux

package processtest

import (
	"os/exec"
	"runtime"
)

// mcpTimeoutDiagnostics cannot signal a process for a goroutine dump on
// platforms without SIGQUIT, so it reports that explicitly. The failure message
// still begins with the timeout line supplied by rpc.
func mcpTimeoutDiagnostics(cmd *exec.Cmd, capture *mcpStderrCapture) string {
	return "goroutine dumps are unavailable on " + runtime.GOOS + ": SIGQUIT is required\n"
}
