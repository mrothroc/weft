//go:build unix

package e2eutil

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	if os.Getenv("WEFT_RUNNER_CONTROL") != "" || os.Getenv(watchdogSentinelEnv) != "" {
		RunTests(m)
		return
	}
	os.Exit(runtimeenv.Run(m.Run))
}

// The child runs the extracted runner itself. Abnormal exits intentionally
// bypass cleanup so only the detached watchdog can retire the recorded group.
func TestIsolatedRunnerChild(t *testing.T) {
	mode := os.Getenv("WEFT_RUNNER_CONTROL")
	if mode == "" {
		t.Skip("subprocess control")
	}
	evidence := os.Getenv("WEFT_RUNNER_EVIDENCE")
	child := exec.Command("/bin/sh", "-c", "exec sleep 60")
	done, _, err := StartInProcessGroup(child)
	if err != nil {
		t.Fatal(err)
	}
	// Publish home before pid: the parent keys readiness on pid, so observing
	// the atomically published pid implies home is already complete when the
	// parent later reads it in the pass/fail modes.
	if err = publishEvidenceFile(filepath.Join(evidence, "home"), []byte(os.Getenv("HOME"))); err != nil {
		t.Fatal(err)
	}
	if err = publishEvidenceFile(filepath.Join(evidence, "pid"), []byte(strconv.Itoa(child.Process.Pid))); err != nil {
		t.Fatal(err)
	}
	switch mode {
	case "pass":
		StopProcessGroup(t, child, done)
	case "fail":
		StopProcessGroup(t, child, done)
		t.Error("deliberate runner failure")
	case "panic":
		panic("deliberate runner panic")
	case "timeout", "signal":
		select {}
	default:
		t.Fatalf("unknown runner control %q", mode)
	}
}

func TestIsolatedRunnerExitAndWatchdog(t *testing.T) {
	manifest, err := e2ehost.Build(FindRepoRoot(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"list", "pass", "fail", "panic", "timeout", "signal"} {
		t.Run(mode, func(t *testing.T) {
			evidence := t.TempDir()
			args := []string{"-test.run=^TestIsolatedRunnerChild$", "-test.count=1", "-test.timeout=10s"}
			selected := manifest
			if mode == "list" {
				args = append(args, "-test.list=TestIsolatedRunnerChild")
				selected = filepath.Join(evidence, "must-not-acquire")
			}
			// Test timeout must occur after host acquisition and owned-child launch.
			if mode == "timeout" {
				args[2] = "-test.timeout=3s"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, args...)
			cmd.Env = append(os.Environ(), "WEFT_RUNNER_CONTROL="+mode, "WEFT_RUNNER_EVIDENCE="+evidence, e2ehost.Env+"="+selected, "TMPDIR="+evidence, runtimeenv.MarkerEnv+"=0")
			logs := newWorkerStderr()
			cmd.Stdout, cmd.Stderr = logs, logs
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			if mode == "signal" {
				deadline := time.NewTimer(10 * time.Second)
				defer deadline.Stop()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
			ready:
				for {
					if _, err := os.Stat(filepath.Join(evidence, "pid")); err == nil {
						break ready
					}
					select {
					case err := <-exited:
						t.Fatalf("signal control exited before readiness: %v\n%s", err, logs.String())
					case <-deadline.C:
						t.Fatalf("signal control never became ready: %s", logs.String())
					case <-ticker.C:
					}
				}
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			err := <-exited
			wantSuccess := mode == "list" || mode == "pass"
			if (err == nil) != wantSuccess {
				t.Fatalf("runner exit for %s: %v\n%s", mode, err, logs.String())
			}
			if mode == "list" {
				if !strings.Contains(logs.String(), "TestIsolatedRunnerChild") {
					t.Fatal("list control omitted identity")
				}
				if _, err := os.Stat(filepath.Join(evidence, "pid")); !os.IsNotExist(err) {
					t.Fatal("listing started a fixture")
				}
				return
			}
			raw, err := os.ReadFile(filepath.Join(evidence, "pid"))
			if err != nil {
				t.Fatalf("child not launched before exit: %v\n%s", err, logs.String())
			}
			pid, err := strconv.Atoi(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			if pid <= 1 {
				t.Fatal("unsafe child identity")
			}
			deadline := time.Now().Add(10 * time.Second)
			for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				t.Fatal(fmt.Errorf("watchdog left child %d available: %w", pid, err))
			}
			if mode == "pass" || mode == "fail" {
				home, err := os.ReadFile(filepath.Join(evidence, "home"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(string(home)); !os.IsNotExist(err) { // #nosec G703 -- Read-only check of the isolated HOME recorded by the test-owned child.
					t.Fatalf("normal runner return skipped isolation cleanup: %v", err)
				}
			}
		})
	}
}

// publishEvidenceAfterWrite, when non-nil, runs after the evidence payload has
// been written to its temporary file but before it is renamed to its final
// path. Tests use it to observe the intermediate state deterministically.
var publishEvidenceAfterWrite func()

// publishEvidenceFile publishes test evidence at path so that a reader which
// observes the final path observes its complete content. Writing in place, as
// os.WriteFile does, creates and truncates the final path before writing it,
// leaving a window where the path exists but is empty; the re-exec'd parent's
// readiness check can fire in that window and then fail parsing an empty pid
// file. Writing the full payload to a temporary file in the same directory and
// renaming it into place removes that window: the final name appears only once
// whole. The child calls this for home before pid, so a parent that keys
// readiness on the atomic pid observes complete home too.
func publishEvidenceFile(path string, content []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".evidence-*") // #nosec G304 G703 -- Parent test supplies its owned t.TempDir to this reexec helper.
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // #nosec G703 -- Parent test supplies its owned t.TempDir to this reexec helper.
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if publishEvidenceAfterWrite != nil {
		publishEvidenceAfterWrite()
	}
	return os.Rename(tmpName, path) // #nosec G703 -- Parent test supplies its owned t.TempDir to this reexec helper.
}

// TestPublishEvidenceFileNeverExposesPartialContent proves the publish helper
// never makes the final path visible before its content is complete. The hook
// runs in the window the old create/truncate-then-write behaviour exposed; with
// that behaviour the final path already exists at the hook, so the assertion
// below fails.
func TestPublishEvidenceFileNeverExposesPartialContent(t *testing.T) {
	dir := t.TempDir()
	final := filepath.Join(dir, "evidence")
	hookRan := false
	publishEvidenceAfterWrite = func() {
		hookRan = true
		if _, err := os.Stat(final); err == nil {
			t.Error("final evidence path visible before its content was complete")
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", final, err)
		}
	}
	defer func() { publishEvidenceAfterWrite = nil }()

	want := []byte("complete-evidence")
	if err := publishEvidenceFile(final, want); err != nil {
		t.Fatal(err)
	}
	if !hookRan {
		t.Fatal("pre-rename hook did not run")
	}
	got, err := os.ReadFile(final)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("published content = %q, want %q", got, want)
	}
}
