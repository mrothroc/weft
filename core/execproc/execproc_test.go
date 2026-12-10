package execproc

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func requireUnixShell(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell scripts")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}
	return sh
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	requireUnixShell(t)
	path := filepath.Join(t.TempDir(), "script.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return path
}

func evalPath(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("eval symlinks for %q: %v", path, err)
	}
	return resolved
}

func TestNamedWaitDelayConstants(t *testing.T) {
	if StdioWaitDelay != 3*time.Second {
		t.Fatalf("StdioWaitDelay = %v, want 3s", StdioWaitDelay)
	}
	if CLIWaitDelay != 5*time.Second {
		t.Fatalf("CLIWaitDelay = %v, want 5s", CLIWaitDelay)
	}
	if StdioWaitDelay >= CLIWaitDelay {
		t.Fatalf("StdioWaitDelay = %v should remain tighter than CLIWaitDelay = %v", StdioWaitDelay, CLIWaitDelay)
	}
}

func TestRunSuccessCapturesBothStreams(t *testing.T) {
	script := writeScript(t, "printf 'on stdout\\n'\nprintf 'on stderr\\n' >&2\n")

	result := Run(context.Background(), Spec{Binary: script})

	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	if result.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", result.ExitCode)
	}
	if result.Stdout != "on stdout\n" {
		t.Errorf("Stdout = %q", result.Stdout)
	}
	if result.Stderr != "on stderr\n" {
		t.Errorf("Stderr = %q", result.Stderr)
	}
	if result.Err != nil {
		t.Errorf("Err = %v, want nil", result.Err)
	}
}

func TestRunExitError(t *testing.T) {
	script := writeScript(t, "printf 'bad path\\n' >&2\nexit 7\n")

	result := Run(context.Background(), Spec{Binary: script})

	if result.Class != ExitError {
		t.Fatalf("Class = %v, want ExitError; err=%v", result.Class, result.Err)
	}
	if result.ExitCode != 7 {
		t.Errorf("ExitCode = %d, want 7", result.ExitCode)
	}
	if !strings.Contains(result.Stderr, "bad path") {
		t.Errorf("Stderr = %q, want marker", result.Stderr)
	}
	if result.Err == nil {
		t.Error("Err = nil, want non-nil")
	}
}

func TestRunTimeout(t *testing.T) {
	script := writeScript(t, "sleep 30\n")

	start := time.Now()
	result := Run(context.Background(), Spec{
		Binary:  script,
		Timeout: 300 * time.Millisecond,
	})
	elapsed := time.Since(start)

	if result.Class != Timeout {
		t.Fatalf("Class = %v, want Timeout; err=%v", result.Class, result.Err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("Run took %v, want under 10s", elapsed)
	}
	if result.Err == nil {
		t.Error("Err = nil, want non-nil")
	}
}

func TestRunCancelledByParentCancel(t *testing.T) {
	script := writeScript(t, "sleep 30\n")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()

	result := Run(ctx, Spec{Binary: script})

	if result.Class != Cancelled {
		t.Fatalf("Class = %v, want Cancelled; err=%v", result.Class, result.Err)
	}
	if result.Err == nil {
		t.Error("Err = nil, want non-nil")
	}
}

func TestRunParentDeadlineClassifiedCancelled(t *testing.T) {
	script := writeScript(t, "sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	result := Run(ctx, Spec{Binary: script})

	if result.Class != Cancelled {
		t.Fatalf("Class = %v, want Cancelled; err=%v", result.Class, result.Err)
	}
	if result.Err == nil {
		t.Error("Err = nil, want non-nil")
	}
}

func TestRunStartError(t *testing.T) {
	requireUnixShell(t)
	missingDir := filepath.Join(t.TempDir(), "missing")

	cases := []Spec{
		{Binary: "/nonexistent/execproc-binary"},
		{Binary: "/bin/sh", Dir: missingDir},
	}

	for _, spec := range cases {
		result := Run(context.Background(), spec)
		if result.Class != StartError {
			t.Errorf("Run(%+v).Class = %v, want StartError; err=%v", spec, result.Class, result.Err)
		}
		if result.ExitCode != -1 {
			t.Errorf("Run(%+v).ExitCode = %d, want -1", spec, result.ExitCode)
		}
		if result.Err == nil {
			t.Errorf("Run(%+v).Err = nil, want non-nil", spec)
		}
	}
}

func TestRunWaitDelaySuccess(t *testing.T) {
	script := writeScript(t, "sleep 8 &\nexit 0\n")

	start := time.Now()
	result := Run(context.Background(), Spec{
		Binary:    script,
		WaitDelay: 500 * time.Millisecond,
	})
	elapsed := time.Since(start)

	if elapsed > 5*time.Second {
		t.Fatalf("Run took %v, want under 5s", elapsed)
	}
	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	if !errors.Is(result.Err, exec.ErrWaitDelay) {
		t.Fatalf("Err = %v, want exec.ErrWaitDelay", result.Err)
	}
	if result.ExitCode != 0 {
		t.Errorf("ExitCode = %d, want 0", result.ExitCode)
	}
}

func TestRunEnvOverlayAndInherit(t *testing.T) {
	t.Setenv("MARKER", "parent")
	script := writeScript(t, "printf '%s' \"$MARKER\"\n")

	overlay := Run(context.Background(), Spec{
		Binary: script,
		Env:    []string{"MARKER=overlay-wins"},
	})
	if overlay.Stdout != "overlay-wins" {
		t.Fatalf("overlay Stdout = %q, want overlay-wins", overlay.Stdout)
	}

	inherited := Run(context.Background(), Spec{Binary: script})
	if inherited.Stdout != "parent" {
		t.Fatalf("inherited Stdout = %q, want parent", inherited.Stdout)
	}
}

func TestRunReplaceEnvDoesNotInheritParent(t *testing.T) {
	t.Setenv("EXECPROC_PARENT_ONLY", "secret")
	script := writeScript(t, "printf '%s|%s' \"$EXECPROC_CHILD_ONLY\" \"$EXECPROC_PARENT_ONLY\"\n")

	result := Run(context.Background(), Spec{
		Binary:     script,
		Env:        []string{"EXECPROC_CHILD_ONLY=stable"},
		ReplaceEnv: true,
	})
	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	if result.Stdout != "stable|" {
		t.Fatalf("Stdout = %q, want stable|", result.Stdout)
	}
}

func TestRunReplaceEnvWithZeroEntries(t *testing.T) {
	requireUnixShell(t)
	t.Setenv("EXECPROC_PARENT_ONLY", "fixture-ambient")
	env, err := exec.LookPath("env")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  []string
	}{{"nil", nil}, {"empty", []string{}}} {
		t.Run(tc.name, func(t *testing.T) {
			result := Run(t.Context(), Spec{Binary: env, Env: tc.env, ReplaceEnv: true})
			if result.Class != Success || result.Err != nil {
				t.Fatalf("zero-entry child failed: %v %v", result.Class, result.Err)
			}
			if result.Stdout != "" {
				t.Fatal("replacement inherited environment entries")
			}
		})
	}
}

func TestRunBoundedCapture(t *testing.T) {
	script := writeScript(t, "yes O | head -c 10240\nyes E | head -c 10240 >&2\n")

	limited := Run(context.Background(), Spec{
		Binary:          script,
		MaxCaptureBytes: 1024,
	})
	if len(limited.Stdout) != 1024 {
		t.Fatalf("len(Stdout) = %d, want 1024", len(limited.Stdout))
	}
	if len(limited.Stderr) != 1024 {
		t.Fatalf("len(Stderr) = %d, want 1024", len(limited.Stderr))
	}
	if !limited.StdoutTruncated || !limited.StderrTruncated {
		t.Fatalf("truncated flags = stdout:%v stderr:%v, want both true", limited.StdoutTruncated, limited.StderrTruncated)
	}
	if !strings.HasPrefix(limited.Stdout, "O\nO\n") {
		t.Errorf("Stdout prefix = %q", limited.Stdout[:8])
	}
	if !strings.HasPrefix(limited.Stderr, "E\nE\n") {
		t.Errorf("Stderr prefix = %q", limited.Stderr[:8])
	}

	full := Run(context.Background(), Spec{Binary: script})
	if len(full.Stdout) != 10240 || len(full.Stderr) != 10240 {
		t.Fatalf("full capture lengths = stdout:%d stderr:%d, want 10240 each", len(full.Stdout), len(full.Stderr))
	}
	if full.StdoutTruncated || full.StderrTruncated {
		t.Fatalf("full truncated flags = stdout:%v stderr:%v, want false", full.StdoutTruncated, full.StderrTruncated)
	}
}

func TestRunTeeReceivesFullStreams(t *testing.T) {
	script := writeScript(t, "yes S | head -c 4096\nyes R | head -c 4096 >&2\n")
	var stdoutTee, stderrTee bytes.Buffer

	result := Run(context.Background(), Spec{
		Binary:          script,
		MaxCaptureBytes: 128,
		StdoutTee:       &stdoutTee,
		StderrTee:       &stderrTee,
	})

	if len(result.Stdout) != 128 || len(result.Stderr) != 128 {
		t.Fatalf("capture lengths = stdout:%d stderr:%d, want 128 each", len(result.Stdout), len(result.Stderr))
	}
	if stdoutTee.Len() != 4096 || stderrTee.Len() != 4096 {
		t.Fatalf("tee lengths = stdout:%d stderr:%d, want 4096 each", stdoutTee.Len(), stderrTee.Len())
	}
}

func TestRunStdin(t *testing.T) {
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Skip("cat not available")
	}

	result := Run(context.Background(), Spec{
		Binary: cat,
		Stdin:  strings.NewReader("from stdin"),
	})

	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	if result.Stdout != "from stdin" {
		t.Fatalf("Stdout = %q, want stdin content", result.Stdout)
	}
}

func TestRunDir(t *testing.T) {
	pwd, err := exec.LookPath("pwd")
	if err != nil {
		t.Skip("pwd not available")
	}
	dir := t.TempDir()

	result := Run(context.Background(), Spec{Binary: pwd, Dir: dir})

	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	got := evalPath(t, strings.TrimSpace(result.Stdout))
	want := evalPath(t, dir)
	if got != want {
		t.Fatalf("pwd = %q, want %q", got, want)
	}
}

func TestRunArgsAreNotMutated(t *testing.T) {
	printf, err := exec.LookPath("printf")
	if err != nil {
		t.Skip("printf not available")
	}
	args := []string{"%s", "stable"}
	snapshot := append([]string(nil), args...)

	result := Run(context.Background(), Spec{Binary: printf, Args: args})

	if result.Class != Success {
		t.Fatalf("Class = %v, want Success; err=%v", result.Class, result.Err)
	}
	if !reflect.DeepEqual(args, snapshot) {
		t.Fatalf("args mutated: got %#v, want %#v", args, snapshot)
	}
}

func TestRunReplaceEmptyEnvDoesNotInheritParent(t *testing.T) {
	t.Setenv("EXECPROC_PARENT_ONLY", "fake-host-secret")
	script := writeScript(t, "printf '%s' \"$EXECPROC_PARENT_ONLY\"\n")
	for _, env := range [][]string{nil, {}} {
		result := Run(context.Background(), Spec{Binary: script, Env: env, ReplaceEnv: true})
		if result.Class != Success {
			t.Fatalf("empty environment child failed: %v", result.Err)
		}
		if result.Stdout != "" {
			t.Fatalf("empty replacement environment leaked host secret: %q", result.Stdout)
		}
	}
	inherited := Run(context.Background(), Spec{Binary: script})
	if inherited.Stdout != "fake-host-secret" {
		t.Fatalf("inheritance positive control failed: %q", inherited.Stdout)
	}
}
