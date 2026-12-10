//go:build windows

package plugin

import "os"

// terminateSignal is the signal used to request a graceful shutdown of a child
// plugin process before falling back to a hard Kill. Windows does not support
// POSIX SIGTERM delivery to another process — os.Process.Signal only honors
// os.Kill there — so a terminate request degrades to os.Kill. The caller's
// hard-kill fallback is therefore reached immediately, which is the correct
// best-effort behavior on Windows.
var terminateSignal os.Signal = os.Kill
