//go:build unix

package processtest

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// The process-drain helper comes from the shared, cached build: it never polls
// host load, so a loaded host cannot hold it in a fixed sleep. The only wait
// left is the shared compile admission, under the test's context.
func TestProcessDrainFixtureBuildNeverPollsHostLoad(t *testing.T) {
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	if err := os.WriteFile(filepath.Join(dir, "uptime"), []byte("#!/bin/sh\n: > '"+mark+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	binary := buildProcessDrainStdioHelperAt(t, root)
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("process-drain helper binary: %v", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("building the process-drain helper polled host load")
	}
}
