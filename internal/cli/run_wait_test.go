//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type waitFixture struct {
	root, id string
	release  chan struct{}
	out      bytes.Buffer
	done     chan error
}

func startWaitFixture(t *testing.T) *waitFixture {
	t.Helper()
	return startWaitOutcome(t, "", "text")
}

func startWaitOutcome(t *testing.T, outcome, format string) *waitFixture {
	t.Helper()
	root, engine, _, adhoc, deps := cliWorkflowFixture(t)
	w := &waitFixture{root: root, release: make(chan struct{}), done: make(chan error, 1)}
	started := make(chan string, 1)
	if outcome == "" {
		adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return dispatchParityEngine{}, nil }
	} else {
		engine.outcome = outcome
	}
	adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			started <- in.Lease.Run.RunID
			select {
			case <-w.release:
				return next(ctx, in)
			case <-ctx.Done():
				return worker.RunObservation{}, ctx.Err()
			}
		}
	}
	installCLIFixtureTool(t, deps)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetOut(&w.out)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root, "--output-format", format})
	go func() { w.done <- tasksDispatchCmd.Execute(); close(w.done) }()
	t.Cleanup(func() { cancel(); <-w.done })
	select {
	case w.id = <-started:
	case err := <-w.done:
		t.Fatalf("early dispatch exit %v: %s", err, w.out.String())
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return w
}

func (w *waitFixture) recordBase() string {
	key := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	return filepath.Join(os.Getenv("WEFT_RUNTIME_DIR"), "run-outcomes", key(w.root), key(w.id))
}

// Capture the exact record at the engine barrier. A waiter must not modify
// it, replace the writer lock, or drive the run to a terminal outcome.
func (w *waitFixture) unchanged(t *testing.T) func() {
	t.Helper()
	base := w.recordBase()
	snapshot := func() ([]byte, os.FileInfo) {
		raw, err := os.ReadFile(base + ".json")
		if err != nil {
			t.Fatal(err)
		}
		lock, err := os.Stat(base + ".lock")
		if err != nil {
			t.Fatal(err)
		}
		return raw, lock
	}
	before, lock := snapshot()
	if !bytes.Contains(before, []byte(`"state":"running"`)) {
		t.Fatal("missing running record")
	}
	return func() {
		after, current := snapshot()
		if !bytes.Equal(before, after) || !os.SameFile(lock, current) {
			t.Fatal("wait changed active run")
		}
		select {
		case <-w.done:
			t.Fatal("wait terminated dispatch")
		default:
		}
	}
}

func (w *waitFixture) finish(t *testing.T) string {
	t.Helper()
	close(w.release)
	if err := <-w.done; err != nil {
		t.Fatalf("dispatch failed: %v\n%s", err, w.out.String())
	}
	_, line, ok := strings.Cut(w.out.String(), "\noutcome=")
	if !ok || !strings.HasPrefix(line, "completed exit_code=0 ") {
		t.Fatal(w.out.String())
	}
	return "outcome=" + line
}

type waitChild struct {
	cmd         *exec.Cmd
	out, stderr bytes.Buffer
	done        chan struct{}
	err         error
	readyPath   string
}

func launchWait(t *testing.T, root, id string, args ...string) *waitChild {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	argv := []string{"-test.run=^TestDisabledPluginCLIChild$", "--", "--disabled-policy-cli", "run", "wait", id, "--root", root}
	c := &waitChild{cmd: exec.CommandContext(ctx, exe, append(argv, args...)...), done: make(chan struct{}), readyPath: filepath.Join(t.TempDir(), "ready")}
	c.cmd.Dir = root
	c.cmd.Env = append(os.Environ(), runWaitReadyTrace+"="+c.readyPath)
	c.cmd.Stdout = &c.out
	c.cmd.Stderr = &c.stderr
	if err := c.cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	go func() { c.err = c.cmd.Wait(); close(c.done) }()
	t.Cleanup(func() { cancel(); <-c.done })
	return c
}

// blocked waits for the child to prove its signal handler is installed. The
// wait is bounded by the child's own lifetime: exec.CommandContext kills it at
// its 8s context deadline, closing done, so a child that exits first fails with
// its captured output instead of hanging.
func (c *waitChild) blocked(t *testing.T) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(c.readyPath); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-c.done:
			t.Fatalf("wait exited before its handler was ready: %v %s %s", c.err, c.out.String(), c.stderr.String())
		case <-tick.C:
		}
	}
}

func (c *waitChild) check(t *testing.T, code int, line, reason string) {
	t.Helper()
	<-c.done
	var exit *exec.ExitError
	if c.cmd.ProcessState.ExitCode() != code || c.err != nil && !errors.As(c.err, &exit) || c.out.String() != line || !strings.Contains(c.stderr.String(), reason) {
		t.Fatalf("want exit %d stdout %q reason %q, got %v stdout %q stderr %q", code, line, reason, c.err, c.out.String(), c.stderr.String())
	}
}

func TestRunWaitAlreadyFinished(t *testing.T) {
	w := startWaitFixture(t)
	line := w.finish(t)
	launchWait(t, w.root, w.id).check(t, 0, line, "")
	launchWait(t, w.root, "another-run").check(t, 10, "", "run_unknown")
}

func TestRunWaitFinishesWhileWaiting(t *testing.T) {
	w := startWaitFixture(t)
	c := launchWait(t, w.root, w.id)
	c.blocked(t)
	c.check(t, 0, w.finish(t), "")
}

func TestRunWaitUnknownID(t *testing.T) {
	isolateSingleShotRuntime(t)
	root := readOnlyChildCwd(t)
	launchWait(t, root, "no-such-run").check(t, 10, "", "run_unknown")
	if err := checkInspectionRuntime(os.Getenv("WEFT_RUNTIME_DIR")); err != nil {
		t.Fatal(err)
	}
}

func TestRunWaitTimeout(t *testing.T) {
	w := startWaitFixture(t)
	check := w.unchanged(t)
	launchWait(t, w.root, w.id, "--timeout", "50ms").check(t, 11, "", "wait_timeout")
	check()
	line := w.finish(t)
	launchWait(t, w.root, w.id).check(t, 0, line, "")
}

func TestRunWaitSIGINT(t *testing.T) { checkWaitSignal(t, syscall.SIGINT) }

func TestRunWaitSIGTERM(t *testing.T) { checkWaitSignal(t, syscall.SIGTERM) }

func checkWaitSignal(t *testing.T, sig os.Signal) {
	t.Helper()
	w := startWaitFixture(t)
	c := launchWait(t, w.root, w.id)
	c.blocked(t)
	check := w.unchanged(t)
	if err := c.cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	c.check(t, 130, "", "interrupted")
	check()
	line := w.finish(t)
	launchWait(t, w.root, w.id).check(t, 0, line, "")
}

func TestRunWaitNonzeroOutcome(t *testing.T) {
	for _, tc := range []struct {
		outcome string
		code    int
	}{{"failed", 5}, {"escalated", 3}} {
		t.Run(tc.outcome, func(t *testing.T) {
			w := startWaitOutcome(t, tc.outcome, "text")
			close(w.release)
			err := <-w.done
			if commandExitCode(err) != tc.code {
				t.Fatalf("dispatch: %v\n%s", err, w.out.String())
			}
			_, line, ok := strings.Cut(w.out.String(), "\noutcome=")
			if !ok || !strings.HasPrefix(line, tc.outcome+" exit_code=") || !strings.Contains(line, "error_kind=") {
				t.Fatal(w.out.String())
			}
			launchWait(t, w.root, w.id).check(t, tc.code, "outcome="+line, "")
		})
	}
}

func TestRunWaitJSONDispatch(t *testing.T) {
	w := startWaitOutcome(t, "", "json")
	close(w.release)
	if err := <-w.done; err != nil {
		t.Fatal(err)
	}
	var view dispatch.RunTerminal
	if err := json.Unmarshal(w.out.Bytes(), &view); err != nil || view.Outcome != "completed" {
		t.Fatalf("%v: %s", err, w.out.String())
	}
	launchWait(t, w.root, w.id).check(t, 0, runTerminalLine(w.id, view), "")
}

func TestRunWaitInvalidTimeout(t *testing.T) {
	isolateSingleShotRuntime(t)
	root := readOnlyChildCwd(t)
	for _, value := range []string{"", "0s", "-1s", "broken"} {
		launchWait(t, root, "test", "--timeout="+value).check(t, 2, "", "invalid_wait_timeout")
	}
}

func TestRunWaitRejectsUnpublishedAndCorrupt(t *testing.T) {
	w := startWaitFixture(t)
	path := w.recordBase() + ".json"
	running, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	w.finish(t)
	terminal, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{running, []byte("{"), bytes.ReplaceAll(terminal, []byte(w.id), []byte("foreign")), bytes.ReplaceAll(terminal, []byte(`"exit_code":0`), []byte(`"exit_code":130`))} {
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		launchWait(t, w.root, w.id).check(t, 2, "", "outcome_unavailable")
	}
	// Even a confirmed operation is insufficient to reconstruct the final exit.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	launchWait(t, w.root, w.id).check(t, 2, "", "outcome_unavailable")
}
