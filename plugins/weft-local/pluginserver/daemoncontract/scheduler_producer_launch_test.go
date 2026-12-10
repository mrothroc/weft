package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_ProcessObservationSkipsCompensation(t *testing.T) {
	raw := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: context.Canceled}
	projected := executor.ProcessObservationFailure(raw)
	for name, cause := range map[string]error{"raw": raw, "projected": projected, "wrapped": fmt.Errorf("wrapped: %w", raw), "joined": errors.Join(context.DeadlineExceeded, projected), "reverse": errors.Join(raw, context.DeadlineExceeded)} {
		t.Run(name, func(t *testing.T) { nativeLaunchDisposition(t, cause, raw) })
	}
}

func TestSchedulerProducer_PreLaunchCancellationKeepsCompensation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "child-effects")
			binary := filepath.Join(t.TempDir(), "engine")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf x >> '"+marker+"'\n")
			input := &prelaunchStdioExecutor{Executor: stdio.NewStdioExecutor(binary), cause: cause}
			nativeLaunchDisposition(t, cause, nil, input)
			var observation *execproc.ProcessObservationError
			if !errors.Is(input.last, cause) || errors.As(input.last, &observation) || !input.evidence.NotStarted || !input.evidence.DrainKnown {
				t.Fatalf("pre-launch evidence/cause changed: %+v %v", input.evidence, input.last)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-launch cancellation ran child: %v", err)
			}
		})
	}
}

func nativeLaunchDisposition(t *testing.T, cause error, observation *execproc.ProcessObservationError, inputs ...iexecutor.Executor) {
	t.Helper()
	f := newNativeProducerFixture(t)
	id := f.task("launch disposition")
	f.workflow()
	f.pass(1)
	b, lease, authority := f.clockedLease(t, nil)
	var calls []string
	f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		switch method {
		case daemonproto.MethodSchedulerNack, daemonproto.MethodSchedulerFail, daemonproto.MethodTaskReleaseClaim, daemonproto.MethodTaskFail, daemonproto.MethodWorkerFail, daemonproto.MethodWorkerEscalate, daemonproto.MethodWorkerComplete:
			calls = append(calls, method)
		}
		return next(ctx, method, raw)
	}
	var input iexecutor.Executor = nativeEventExecutor(func(context.Context, string, *iexecutor.Quest) (<-chan iexecutor.Event, error) { return nil, cause })
	if len(inputs) > 0 {
		input = inputs[0]
	}
	engine := nativeEventRuntime(t, input)
	_, done := f.runOnce(t, b, lease, authority, engine, &nativeRetryGate{})
	out := nativeAwait(t, done)
	want := daemonproto.MethodWorkerFail
	terminal := executor.TerminalReportFail
	if observation != nil {
		want = daemonproto.MethodWorkerEscalate
		terminal = executor.TerminalReportEscalate
		var typed *execproc.ProcessObservationError
		if !errors.Is(out.err, observation) || !errors.As(out.err, &typed) {
			t.Fatalf("process-observation cause erased: %v", out.err)
		}
	} else if out.err == nil || !strings.Contains(out.err.Error(), cause.Error()) {
		// Native startup failures cross the event adapter as meaningful text;
		// arbitrary Go sentinel identity is not a provider wire contract.
		t.Fatalf("pre-launch cancellation cause erased: %v", out.err)
	}
	if len(calls) != 1 || calls[0] != want || out.observation.Terminal.Kind != terminal || !out.observation.Terminal.Confirmed {
		t.Fatalf("launch disposition duplicated or compensated before finalizer: calls=%v terminal=%+v err=%v", calls, out.observation.Terminal, out.err)
	}
	if f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='failed' AND run_attempt=1", id) != 1 || f.count("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID) != 1 {
		t.Fatal("accepted launch disposition lost exact queue/feedback settlement")
	}
	if observation == nil {
		t.Logf("real pre-launch cancellation: accepted failure=%v; failed queue rows=%d; pending retry rows=%d", out.observation.Terminal.Confirmed, f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='failed'", id), f.count("SELECT count(*) FROM task_queue WHERE task_id=? AND status='pending'", id))
	}
	f.reconcile()
	if f.capacity() != 0 {
		t.Fatalf("accepted launch disposition retained capacity: %d", f.capacity())
	}
}

// The cancellation is inside the launch adapter, leaving the worker lease and
// parent context live. This matches the retained legacy pre-launch fixture.
type prelaunchStdioExecutor struct {
	iexecutor.Executor
	cause, last error
	evidence    execproc.ProcessEvidence
}

func (*prelaunchStdioExecutor) BeforeStart(context.Context, string) error               { return nil }
func (*prelaunchStdioExecutor) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (e *prelaunchStdioExecutor) Finished(_ context.Context, p execproc.ProcessEvidence) error {
	e.evidence = p
	return nil
}
func (e *prelaunchStdioExecutor) Execute(ctx context.Context, root string, q *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	var cancel context.CancelFunc
	if errors.Is(e.cause, context.DeadlineExceeded) {
		ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
	} else {
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	defer cancel()
	ch, err := e.Executor.Execute(execproc.WithProcessObserver(ctx, e), root, q)
	e.last = err
	return ch, err
}
