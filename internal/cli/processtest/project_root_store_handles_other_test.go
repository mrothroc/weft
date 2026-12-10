//go:build !darwin && !linux

package processtest

import (
	"runtime"
	"testing"
)

// requireMCPStoreHandleObservation skips a test whose proof needs a live
// handle observation this platform does not provide.
func requireMCPStoreHandleObservation(t *testing.T) {
	t.Helper()
	t.Skip("OS-level open-handle check is unavailable on " + runtime.GOOS)
}

// assertMCPStoreHandles has no live handle observation on this platform. A
// caller that reaches it skipped requireMCPStoreHandleObservation.
func assertMCPStoreHandles(t *testing.T, _ int, _ string) {
	t.Helper()
	t.Fatalf("live SQLite handle observation unavailable on %s", runtime.GOOS)
}
