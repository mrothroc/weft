//go:build unix

package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type workerStartObserver struct {
	cancel                    context.CancelFunc
	before, started, finished int
	proof                     execproc.ProcessEvidence
}

func (o *workerStartObserver) BeforeStart(context.Context, string) error {
	o.before++
	if o.cancel != nil {
		o.cancel()
	}
	return nil
}
func (o *workerStartObserver) Started(context.Context, execproc.ProcessIdentity) error {
	o.started++
	return errors.New("unexpected engine launch")
}
func (o *workerStartObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.finished++
	o.proof = e
	return nil
}

type workerStartProbe struct{}

func (workerStartProbe) Capture(context.Context, int) (execproc.ProcessIdentity, error) {
	return execproc.ProcessIdentity{}, errors.New("unexpected capture after no-start")
}
func (workerStartProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) { return nil, nil }

type workerStartEngine struct {
	binary        string
	localCancel   bool
	localDeadline bool
	calls         int
	observer      workerStartObserver
	cause         error
}

func (e *workerStartEngine) Execute(ctx context.Context, _ executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	launch, cancel := context.WithCancel(ctx)
	defer cancel()
	if e.localCancel {
		e.observer.cancel = cancel
	}
	if e.localDeadline {
		var expire context.CancelFunc
		launch, expire = context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer expire()
	}
	launch = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(launch, &e.observer), workerStartProbe{})
	result := execproc.Run(launch, execproc.Spec{Binary: e.binary, TerminationPolicy: execproc.EngineTermination})
	e.cause = result.Err
	return gate.StageOutput{}, result.Err
}

func workerStartFixture(t *testing.T, mode string) (*workerStartEngine, string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := "LAUNCH_CONTEXT_CANCELLED"
	switch mode {
	case "missing_executable":
		binary = filepath.Join(t.TempDir(), "absent")
		want = "START_EXECUTABLE_NOT_FOUND"
	case "permission":
		binary = t.TempDir()
		want = "START_PERMISSION_DENIED"
	case "invalid_configuration":
		binary = filepath.Join(t.TempDir(), "invalid-format")
		if err := os.WriteFile(binary, []byte("invalid executable format\n"), 0700); err != nil {
			t.Fatal(err)
		}
		want = "START_CONFIGURATION_INVALID"
	}
	return &workerStartEngine{binary: binary, localCancel: mode == "launch_cancelled", localDeadline: mode == "launch_deadline"}, want
}

func TestRunOnceStartFailureSettlesOnce(t *testing.T) {
	for _, mode := range []string{"launch_cancelled", "launch_deadline", "missing_executable", "permission", "invalid_configuration"} {
		t.Run(mode, func(t *testing.T) {
			f := newTrustWorkspace(t, false)
			f.lease.LeaseTimeout = 5 * time.Minute
			backend := &poolEffectBackend{}
			engine, want := workerStartFixture(t, mode)
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			gates := approvingGates()
			runner := NewRunOnceExecutor(RunOnceConfig{Workflow: NewWorkflowRunner(backend, factory, f.provider, gates), Reporter: backend, Provisioner: f.provider, EngineFactory: factory, Gates: gates})
			out, err := runner.RunOnce(t.Context(), RunInput{Lease: *f.lease, Authority: backend, RenewalCadence: 30 * time.Second, NextSequence: 1})
			trace := backend.trace.snapshot()
			o := engine.observer
			if o.before != 1 || o.started != 0 || o.finished != 1 || !o.proof.NotStarted || !o.proof.DrainKnown {
				t.Fatalf("wrong no-start boundary: %+v trace=%v err=%v", o, trace, err)
			}
			fails := 0
			for _, call := range trace {
				if call == "fail" {
					fails++
				}
			}
			var handled *executor.HandledRunError
			if !out.Terminal.Confirmed || out.Terminal.Kind != executor.TerminalReportFail || fails != 1 || engine.calls != 1 || slices.Contains(trace, "decline") || slices.Contains(trace, "escalate") || slices.Contains(trace, "complete") || !errors.As(err, &handled) {
				t.Fatalf("RunOnce start failure did not settle once: terminal=%+v calls=%d trace=%v handled=%v err=%v", out.Terminal, engine.calls, trace, handled != nil, err)
			}
			if !strings.Contains(backend.failReason, want) {
				t.Errorf("workflow neutral start reason=%q, want %s", backend.failReason, want)
			}
			if mode == "launch_cancelled" && !strings.Contains(backend.failReason, context.Canceled.Error()) {
				t.Errorf("workflow diagnostic lost cancellation text: %q", backend.failReason)
			}
			if mode == "launch_deadline" && !strings.Contains(backend.failReason, context.DeadlineExceeded.Error()) {
				t.Errorf("workflow diagnostic lost deadline text: %q", backend.failReason)
			}
			if !errors.Is(err, engine.cause) {
				t.Errorf("workflow handled terminal lost original start cause: %v", err)
			}
			if strings.Contains(backend.failReason, engine.binary) {
				t.Errorf("private executable path leaked into workflow diagnostic: %s", backend.failReason)
			}
		})
	}
}

func TestWorkerLoopDeterministicStartFailureNotRetried(t *testing.T) {
	f := newTrustWorkspace(t, false)
	f.lease.LeaseTimeout = 5 * time.Minute
	backend := &poolEffectBackend{lease: f.lease, polled: make(chan struct{})}
	engine, want := workerStartFixture(t, "missing_executable")
	runPoolEffects(t, backend, f.provider, engine, approvingGates())
	trace := backend.trace.snapshot()
	fails, acquisitions := 0, 0
	for _, call := range trace {
		if call == "fail" {
			fails++
		}
		if call == "acquire" {
			acquisitions++
		}
	}
	if fails != 1 || acquisitions != 1 || engine.calls != 1 || slices.Contains(trace, "decline") || slices.Contains(trace, "escalate") || slices.Contains(trace, "complete") {
		t.Fatalf("deterministic failure retried or double-settled: calls=%d acquisitions=%d trace=%v", engine.calls, acquisitions, trace)
	}
	if !strings.Contains(backend.failReason, want) {
		t.Fatalf("pool neutral start reason=%q, want %s", backend.failReason, want)
	}
}
