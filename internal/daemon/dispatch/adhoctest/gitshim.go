//go:build darwin || linux

package adhoctest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
)

// InstallGitShim puts a git wrapper first on PATH for the rest of the test.
// The wrapper runs body (given the real git path) and then execs the real git.
func InstallGitShim(t *testing.T, body func(git string) string) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	executortest.WriteFakeExecutable(t, filepath.Join(dir, "git"), "#!/bin/sh\n"+body(git)+"exec '"+git+"' \"$@\"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}
