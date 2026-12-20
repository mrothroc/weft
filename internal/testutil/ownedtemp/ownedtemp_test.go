package ownedtemp

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	childEnv      = "OWNEDTEMP_TEST_CHILD"
	childTestRun  = "-test.run=^TestOwnedTempHelperChild$"
	childDeadline = 10 * time.Second
)

// TestOwnedTempHelperChild is re-executed by the parent tests. It returns
// immediately when the dispatch variable is absent.
func TestOwnedTempHelperChild(t *testing.T) {
	prefix := os.Getenv(childEnv)
	if prefix == "" {
		return
	}
	dir, release, err := Create(prefix)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ownedtemp child create:", err)
		os.Exit(2)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload"), []byte("x"), 0600); err != nil { //nolint:gosec // G703: child fixture path under this test's private TMPDIR.
		fmt.Fprintln(os.Stderr, "ownedtemp child write:", err)
		os.Exit(2)
	}
	readonly := filepath.Join(dir, "readonly")
	if err := os.Mkdir(readonly, 0700); err != nil { //nolint:gosec // G703: child fixture path under this test's private TMPDIR.
		fmt.Fprintln(os.Stderr, "ownedtemp child mkdir:", err)
		os.Exit(2)
	}
	if err := os.WriteFile(filepath.Join(readonly, "inner"), []byte("y"), 0600); err != nil { //nolint:gosec // G703: child fixture path under this test's private TMPDIR.
		fmt.Fprintln(os.Stderr, "ownedtemp child write inner:", err)
		os.Exit(2)
	}
	if err := os.Chmod(readonly, 0500); err != nil { //nolint:gosec // G703: child fixture path under this test's private TMPDIR.
		fmt.Fprintln(os.Stderr, "ownedtemp child chmod:", err)
		os.Exit(2)
	}
	if _, err := fmt.Fprintln(os.Stdout, dir); err != nil {
		fmt.Fprintln(os.Stderr, "ownedtemp child report:", err)
		os.Exit(2)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if err := release(); err != nil {
		fmt.Fprintln(os.Stderr, "ownedtemp child release:", err)
		os.Exit(3)
	}
}

type childProcess struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	dir     string
	waited  bool
	waitErr error
}

func startChild(t *testing.T, prefix string) *childProcess {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, childTestRun)
	cmd.Env = append(os.Environ(), childEnv+"="+prefix)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	child := &childProcess{cmd: cmd, stdin: stdin}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		child.wait(t)
		if child.dir == "" {
			return
		}
		root, err := os.OpenRoot(filepath.Dir(child.dir))
		if err != nil {
			return
		}
		defer func() { _ = root.Close() }()
		_ = removeTree(root, filepath.Base(child.dir))
	})
	child.dir = readChildPath(t, stdout)
	if !strings.HasPrefix(filepath.Base(child.dir), prefix) {
		t.Fatalf("child reported %q for prefix %q", child.dir, prefix)
	}
	return child
}

func readChildPath(t *testing.T, stdout io.Reader) string {
	t.Helper()
	lines := make(chan string, 1)
	failures := make(chan error, 1)
	go func() {
		line, err := bufio.NewReader(stdout).ReadString('\n')
		if err != nil && line == "" {
			failures <- err
			return
		}
		lines <- strings.TrimSpace(line)
	}()
	select {
	case line := <-lines:
		if line == "" {
			t.Fatal("child reported an empty directory path")
		}
		return line
	case err := <-failures:
		t.Fatalf("read child directory path: %v", err)
		return ""
	case <-time.After(childDeadline):
		t.Fatal("timed out waiting for child directory path")
		return ""
	}
}

func (c *childProcess) wait(t *testing.T) {
	t.Helper()
	if c.waited {
		return
	}
	c.waited = true
	done := make(chan error, 1)
	go func() { done <- c.cmd.Wait() }()
	select {
	case c.waitErr = <-done:
	case <-time.After(childDeadline):
		t.Fatal("timed out waiting for child process")
	}
}

func TestSweepRemovesDirectoryAfterOwnerIsKilled(t *testing.T) {
	if !ownerLockSupported {
		t.Skip("ownership lock requires unix")
	}
	t.Setenv("TMPDIR", t.TempDir())
	child := startChild(t, "ownedtemp-test-")
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.wait(t)
	assertExists(t, child.dir)
	if _, err := os.Stat(child.dir + ownerSuffix); err != nil {
		t.Errorf("owner file missing after the owner was killed: %v", err)
	}

	dir, release, err := Create("ownedtemp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	assertMissing(t, child.dir)
	assertMissing(t, child.dir+ownerSuffix)
	assertExists(t, dir)
}

func TestSweepKeepsDirectoryWhileOwnerIsAlive(t *testing.T) {
	if !ownerLockSupported {
		t.Skip("ownership lock requires unix")
	}
	t.Setenv("TMPDIR", t.TempDir())
	child := startChild(t, "ownedtemp-test-")
	dir, release, err := Create("ownedtemp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	assertExists(t, child.dir)
	assertExists(t, child.dir+ownerSuffix)
	assertExists(t, dir)

	if err := child.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	child.wait(t)
	if child.waitErr != nil {
		t.Fatalf("child exit after release: %v", child.waitErr)
	}
	assertMissing(t, child.dir)
	assertMissing(t, child.dir+ownerSuffix)
}

func TestSweepKeepsDirectoryWithoutOwnerFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	legacy := filepath.Join(tmp, "ownedtemp-test-legacy")
	if err := os.Mkdir(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "keep"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, release, err := Create("ownedtemp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	assertExists(t, legacy)
	assertExists(t, filepath.Join(legacy, "keep"))
	assertExists(t, dir)
}

func TestReleaseLeavesNothingBehind(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	_, release, err := Create("ownedtemp-test-")
	if err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	matches, err := filepath.Glob(filepath.Join(tmp, "ownedtemp-test-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Fatalf("release left entries behind: %v", matches)
	}
}

func TestCreateRejectsUnsafePrefix(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	for _, prefix := range []string{"", "a/b-", "noseparator"} {
		dir, release, err := Create(prefix)
		if err == nil {
			if release != nil {
				_ = release()
			}
			t.Errorf("Create(%q) accepted and made %q", prefix, dir)
		}
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("rejected prefixes created entries: %v", entries)
	}
}

func TestSweepIgnoresOtherPrefixes(t *testing.T) {
	if !ownerLockSupported {
		t.Skip("ownership lock requires unix")
	}
	t.Setenv("TMPDIR", t.TempDir())
	child := startChild(t, "ownedtemp-other-")
	if err := child.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	child.wait(t)
	assertExists(t, child.dir)
	assertExists(t, child.dir+ownerSuffix)

	dir, release, err := Create("ownedtemp-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release() })
	assertExists(t, child.dir)
	assertExists(t, child.dir+ownerSuffix)
	assertExists(t, dir)
}

func assertExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %q to exist: %v", path, err)
	}
}

func assertMissing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %q to be absent: %v", path, err)
	}
}
