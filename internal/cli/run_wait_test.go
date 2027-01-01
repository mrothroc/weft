//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

type waitFixture struct {
	root, id string
	release  chan struct{}
	out      bytes.Buffer
	done     chan error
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

func launchWait(t *testing.T, root, id string, args ...string) *clifixture.WaitChild {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return clifixture.LaunchWait(t, exe, root, id, args...)
}

func TestRunWaitUnknownID(t *testing.T) {
	isolateSingleShotRuntime(t)
	root := readOnlyChildCwd(t)
	launchWait(t, root, "no-such-run").Check(t, 10, "", "run_unknown")
	if err := checkInspectionRuntime(os.Getenv("WEFT_RUNTIME_DIR")); err != nil {
		t.Fatal(err)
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
	launchWait(t, w.root, w.id).Check(t, 0, runTerminalLine(w.id, view), "")
}
