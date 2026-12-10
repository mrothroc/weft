//go:build !windows

package plugin

import (
	"os"
	"syscall"
)

// terminateSignal is the signal used to request a graceful shutdown of a child
// plugin process before falling back to a hard Kill. On POSIX systems this is
// SIGTERM, the conventional "please terminate" request.
var terminateSignal os.Signal = syscall.SIGTERM
