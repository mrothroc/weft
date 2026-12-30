//go:build darwin || linux

package foregroundtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// The parity probe supplies a result in the managed fixture worktree.
type dispatchParityEngine struct{}

func (dispatchParityEngine) Execute(ctx context.Context, _ executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
	path := filepath.Join(workspace.RootDir, "result.txt")
	body, err := os.ReadFile(path)
	if err != nil {
		return gate.StageOutput{}, err
	}
	if err := os.WriteFile(path, append(body, "fixture stage\n"...), 0600); err != nil { // #nosec G703 -- The managed workspace is under the test runtime directory created by t.TempDir, with a fixed basename.
		return gate.StageOutput{}, err
	}
	cmd := exec.CommandContext(ctx, "git", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false",
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "fixture")
	cmd.Dir = workspace.RootDir
	if output, err := cmd.CombinedOutput(); err != nil {
		return gate.StageOutput{}, fmt.Errorf("commit parity fixture: %w: %s", err, output)
	}
	return gate.StageOutput{Stage: "work", Data: "fixture committed"}, nil
}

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
		engine.Outcome = outcome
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

func launchWait(t *testing.T, root, id string, args ...string) *clifixture.WaitChild {
	t.Helper()
	return clifixture.LaunchWait(t, cliartifact.RequiredCLIExecutable(t), root, id, args...)
}

func waitChildCwd(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestRunWaitAlreadyFinished(t *testing.T) {
	w := startWaitFixture(t)
	line := w.finish(t)
	launchWait(t, w.root, w.id).Check(t, 0, line, "")
	launchWait(t, w.root, "another-run").Check(t, 10, "", "run_unknown")
}

func TestRunWaitFinishesWhileWaiting(t *testing.T) {
	w := startWaitFixture(t)
	c := launchWait(t, w.root, w.id)
	c.Blocked(t)
	c.Check(t, 0, w.finish(t), "")
}

func TestRunWaitTimeout(t *testing.T) {
	w := startWaitFixture(t)
	check := w.unchanged(t)
	launchWait(t, w.root, w.id, "--timeout", "50ms").Check(t, 11, "", "wait_timeout")
	check()
	line := w.finish(t)
	launchWait(t, w.root, w.id).Check(t, 0, line, "")
}

func TestRunWaitSIGINT(t *testing.T) { checkWaitSignal(t, syscall.SIGINT) }

func TestRunWaitSIGTERM(t *testing.T) { checkWaitSignal(t, syscall.SIGTERM) }

func checkWaitSignal(t *testing.T, sig os.Signal) {
	t.Helper()
	w := startWaitFixture(t)
	c := launchWait(t, w.root, w.id)
	c.Blocked(t)
	check := w.unchanged(t)
	if err := c.Cmd.Process.Signal(sig); err != nil {
		t.Fatal(err)
	}
	c.Check(t, 130, "", "interrupted")
	check()
	line := w.finish(t)
	launchWait(t, w.root, w.id).Check(t, 0, line, "")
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
			if cli.CommandExitCodeForTest(testaccess.New(), err) != tc.code {
				t.Fatalf("dispatch: %v\n%s", err, w.out.String())
			}
			_, line, ok := strings.Cut(w.out.String(), "\noutcome=")
			if !ok || !strings.HasPrefix(line, tc.outcome+" exit_code=") || !strings.Contains(line, "error_kind=") {
				t.Fatal(w.out.String())
			}
			launchWait(t, w.root, w.id).Check(t, tc.code, "outcome="+line, "")
		})
	}
}

func TestRunWaitInvalidTimeout(t *testing.T) {
	clifixture.IsolateRuntime(t)
	root := waitChildCwd(t)
	for _, value := range []string{"", "0s", "-1s", "broken"} {
		launchWait(t, root, "test", "--timeout="+value).Check(t, 2, "", "invalid_wait_timeout")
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
		if err := os.WriteFile(path, raw, 0600); err != nil { // #nosec G703 -- Fixture-owned run outcome record under the isolated test runtime root.
			t.Fatal(err)
		}
		launchWait(t, w.root, w.id).Check(t, 2, "", "outcome_unavailable")
	}
	// Even a confirmed operation is insufficient to reconstruct the final exit.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	launchWait(t, w.root, w.id).Check(t, 2, "", "outcome_unavailable")
}
