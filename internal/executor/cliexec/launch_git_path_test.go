package cliexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestLaunchPATHLookupHelper(t *testing.T) {
	if os.Getenv("WEFT_PATH_LOOKUP_HELPER") != "1" {
		return
	}
	git, err := exec.LookPath("git")
	if err != nil {
		os.Exit(93)
	}
	fmt.Print(git)
	os.Exit(0)
}

func TestLaunchPATHFallbackDifferentCWD(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("kernel procfs lookup counterexample; portable binding tests run on every host")
	}
	for _, mode := range []string{"literal", "indirect", "candidate"} {
		t.Run(mode, func(t *testing.T) {
			engineDir := repositoryFixture(t)
			parentDir := t.TempDir()
			realGit, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(engineDir, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realGit, filepath.Join(bin, "git")); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "metadata-entered")
			fallback := t.TempDir()
			executortest.WriteFakeExecutable(t, filepath.Join(fallback, "git"), "#!/bin/sh\nprintf entered > '"+marker+"'\nexec '"+realGit+"' \"$@\"\n")
			first := "/proc/self/cwd/bin"
			if mode == "indirect" {
				first = filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink("/proc/self/cwd/bin", first); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "candidate" {
				first = t.TempDir()
				if err := os.Symlink("/proc/self/cwd/bin/git", filepath.Join(first, "git")); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(parentDir)
			t.Setenv("PATH", first+":"+fallback)
			selected, err := exec.LookPath("git")
			if err != nil || selected != filepath.Join(fallback, "git") {
				t.Fatalf("parent did not select fallback: %s %v", selected, err)
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			child := exec.CommandContext(t.Context(), self, "-test.run=^TestLaunchPATHLookupHelper$")
			child.Dir = engineDir
			child.Env = append(os.Environ(), "WEFT_PATH_LOOKUP_HELPER=1")
			selectedByChild, err := child.Output()
			if err != nil || string(selectedByChild) != filepath.Join(first, "git") {
				t.Fatalf("child did not select earlier Git: %s %v", selectedByChild, err)
			}
			requireGitUnavailable(t, Run(t.Context(), Invocation{Binary: "/must-not-start", Dir: engineDir}))
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("metadata ran before PATH binding refusal")
			}
		})
	}
}

func TestLaunchPATHNamespaceProfiles(t *testing.T) {
	for _, path := range []string{"/proc/self/cwd", "/proc/thread-self/root", "/proc/123/cwd", "/proc/curproc/file", "/proc/curthread/file", "/dev/fd/3", "/dev/stdin", "/dev/stdout", "/dev/stderr", "/proc/self/../../ordinary"} {
		if !processRelativePath(path, "123") {
			t.Errorf("namespace accepted: %s", path)
		}
	}
	for _, path := range []string{"/proc/self-tools", "/proc/1234", "/dev/fd-cache", "/ordinary"} {
		if processRelativePath(path, "123") {
			t.Errorf("ordinary name refused: %s", path)
		}
	}
	for _, kind := range []struct {
		fs              int64
		name, component string
	}{{0x9fa0, "", "self"}, {0x9fa0, "", "123"}, {0, "procfs", "curproc"}, {0, "fdesc", "3"}, {0, "fdescfs", "4"}} {
		if classifyLaunchFilesystem(kind.fs, kind.name, kind.component, "123") == nil {
			t.Errorf("namespace mount alias accepted: %+v", kind)
		}
	}
	if err := classifyLaunchFilesystem(0, "apfs", "self", "123"); err != nil {
		t.Fatal("ordinary filesystem refused", err)
	}
}

func TestLaunchPATHWalkLimits(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 42; i++ {
		next := target
		if i < 41 {
			next = filepath.Join(root, strconv.Itoa(i+1))
		}
		if err := os.Symlink(next, filepath.Join(root, strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	cycle := filepath.Join(root, "cycle")
	if err := os.Symlink("cycle", cycle); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	ordinary := filepath.Join(root, "ordinary")
	if err := os.Symlink(target, ordinary); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path        string
		components, bytes int
		wantError         bool
	}{
		{"static", ordinary, 0, 0, false}, {"missing", filepath.Join(root, "missing", "bin"), 0, 0, false},
		{"cycle", cycle, 0, 0, true}, {"not-directory", filepath.Join(file, "bin"), 0, 0, false},
		{"hop-limit", filepath.Join(root, "0"), 0, 0, true}, {"component-limit", target, 4096, 0, true},
		{"byte-limit", target, 0, 256 * 1024, true}, {"path-limit", "/" + strings.Repeat("a", 32*1024), 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := launchPathWalker{check: func() error { return nil }, classify: classifyLaunchNamespace, pid: strconv.Itoa(os.Getpid()), components: tc.components, bytes: tc.bytes}
			if err := w.walk(tc.path); (err != nil) != tc.wantError {
				t.Fatalf("walk error=%v want refusal=%t", err, tc.wantError)
			}
		})
	}
	w := launchPathWalker{check: func() error { return context.Canceled }, classify: classifyLaunchNamespace}
	if !errors.Is(w.walk(target), context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	w = launchPathWalker{check: func() error { return nil }, classify: func(string) error { return os.ErrPermission }}
	if err := w.walk(target); !errors.Is(err, errLaunchGit) {
		t.Fatal("namespace classification uncertainty accepted")
	}
}

func TestLaunchPATHSyntaxAndSuffix(t *testing.T) {
	root := repositoryFixture(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(realGit, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", ".:" + bin, bin + ":", bin + "/../" + filepath.Base(bin), bin + "/.:" + bin} {
		t.Run(path, func(t *testing.T) {
			t.Setenv("PATH", path)
			requireGitUnavailable(t, Run(t.Context(), Invocation{Binary: "/must-not-start", Dir: root}))
		})
	}
	t.Setenv("PATH", bin+":/proc/self/cwd/bin")
	if _, err := prepareLaunchEnv(t.Context(), Invocation{Dir: root}, os.Environ()); err != nil {
		t.Fatalf("unsearched namespace suffix refused: %v", err)
	}
	inherited := append(os.Environ(), "PATH=/mismatch")
	if _, err := prepareLaunchEnv(t.Context(), Invocation{Dir: root}, inherited); err == nil {
		t.Fatal("lookup environment mismatch accepted")
	}
}

func TestLaunchGitUnavailableWrapping(t *testing.T) {
	root := repositoryFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r := Run(ctx, Invocation{Binary: "/must-not-start", Dir: root})
	var unavailable *LaunchGitUnavailableError
	wrapped := fmt.Errorf("preparation: %w", r.Err)
	if r.Class != execproc.Cancelled || !errors.As(wrapped, &unavailable) || !errors.Is(wrapped, context.Canceled) || !errors.Is(wrapped, errLaunchGit) {
		t.Fatalf("typed/cause wrapping lost: %+v", r)
	}
	for _, value := range []string{root, "/must-not-start"} {
		if strings.Contains(wrapped.Error()+r.Stderr, value) {
			t.Fatal("path leaked through preparation wrapper")
		}
	}
}
