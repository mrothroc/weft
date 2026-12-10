//go:build unix

package sqlite_test

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func mutationTestExecutable(t *testing.T) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return binary
}

// Arm before fixture setup: export callbacks can reacquire the pool there too.
// Only the isolated child calls this helper. Exit rather than joining a native
// self-deadlock, so the parent retains the intended failure before its watchdog.
func mutationCallbackReleaseWatchdog(t *testing.T) func() {
	t.Helper()
	watchdog := time.AfterFunc(12*time.Second, func() {
		_, _ = fmt.Fprintln(os.Stderr, "connection must be released before post-commit callbacks")
		os.Exit(1)
	})
	return func() { watchdog.Stop() }
}
