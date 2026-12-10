//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// failingUptime puts an `uptime` first on PATH that records being run and
// fails, and reports whether anything ran it.
func failingUptime(t *testing.T) (ran func() bool) {
	t.Helper()
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	if err := os.WriteFile(filepath.Join(dir, "uptime"), []byte("#!/bin/sh\n: > '"+mark+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() bool { _, err := os.Stat(mark); return err == nil }
}

// The recovery fixtures get their provider test binaries from the shared,
// cached build: they never poll host load, so a loaded host cannot hold them
// in a fixed sleep. The only wait left is the shared compile admission, under
// the test's context.
func TestRecoveryFixtureBuildsNeverPollHostLoad(t *testing.T) {
	ran := failingUptime(t)
	binary := buildRecoveryStdioChild(t)
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("recovery child binary: %v", err)
	}
	if ran() {
		t.Fatal("building the recovery child polled host load")
	}
	helper := buildProcessDrainStdioHelper(t)
	if _, err := os.Stat(helper); err != nil {
		t.Fatalf("process-drain helper binary: %v", err)
	}
	if ran() {
		t.Fatal("building the process-drain helper polled host load")
	}
}
