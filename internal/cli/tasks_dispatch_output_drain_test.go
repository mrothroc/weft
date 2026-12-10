//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type cliDrainWrite struct {
	ctx    context.Context
	text   string
	accept chan struct{}
}

type cliDrainWriter struct {
	requests     chan cliDrainWrite
	release      chan struct{}
	blockOutcome bool
	mu           sync.Mutex
	data         bytes.Buffer
}

func (w *cliDrainWriter) Write(p []byte) (int, error) {
	return w.WriteContext(context.Background(), p)
}
func (w *cliDrainWriter) WriteContext(ctx context.Context, p []byte) (int, error) {
	r := cliDrainWrite{ctx: ctx, text: string(p), accept: make(chan struct{})}
	select {
	case w.requests <- r:
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-w.release:
		return w.record(p)
	}
	if w.blockOutcome && strings.HasPrefix(r.text, "outcome=") {
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-w.release:
			return w.record(p)
		}
	}
	select {
	case <-r.accept:
		return w.record(p)
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-w.release:
		return w.record(p)
	}
}
func (w *cliDrainWriter) record(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.Write(p)
}
func (w *cliDrainWriter) text() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.String()
}

// cliDrainInvoker wraps the display sink supplied by the foreground command,
// so the witness observes delivery after the display enqueue, not just after
// the inner physical acknowledgement.
type cliDrainInvoker struct {
	*mcp.DaemonTool
	queued chan struct{}
}

func (i *cliDrainInvoker) ForegroundDispatchService(display func(executor.EventSink) executor.EventSink) *dispatch.Service {
	return i.DaemonTool.ForegroundDispatchService(func(base executor.EventSink) executor.EventSink {
		return &cliDrainBarrierSink{dispatchDisplaySink: display(base).(*dispatchDisplaySink), queued: i.queued}
	})
}

func installCLIDrainFixtureTool(t *testing.T, deps mcp.DaemonToolDeps, queued chan struct{}) {
	t.Helper()
	tool := &cliDrainInvoker{DaemonTool: mcp.NewDaemonToolWithDeps(nil, deps), queued: queued}
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
}

type cliDrainBarrierSink struct {
	*dispatchDisplaySink
	queued chan struct{}
	once   sync.Once
}

func (s *cliDrainBarrierSink) Deliver(ctx context.Context, e executor.RunEvent) (executor.EventReceipt, error) {
	r, err := s.dispatchDisplaySink.Deliver(ctx, e)
	// A display failure (including queue saturation) is not an enqueue witness.
	if err == nil && s.output.failure() == nil && e.Kind == "state_ack" && bytes.Contains(e.Payload, []byte(`"second"`)) {
		s.once.Do(func() { close(s.queued) })
	}
	return r, err
}

func cliDrainSetupContext(t *testing.T) context.Context {
	t.Helper()
	// Setup follows workflow events, not a latency budget for engine/Git work.
	// Only the package deadline backs it up, reserving the terminal drain window
	// for cleanup before the test process itself would time out.
	setup := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var stop context.CancelFunc
		setup, stop = context.WithDeadline(setup, deadline.Add(-executor.TerminalDrainBudget-time.Second))
		t.Cleanup(stop)
	}
	return setup
}

func TestSingleShotOutputCancellationDrain(t *testing.T) {
	root, engine, _, _, deps := cliWorkflowFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine.second = make(chan struct{})
	queued := make(chan struct{})
	installCLIDrainFixtureTool(t, deps, queued)
	writer := &cliDrainWriter{requests: make(chan cliDrainWrite, 512), release: make(chan struct{})}
	tasksDispatchCmd.SetOut(writer)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	done := make(chan error, 1)
	go func() { done <- tasksDispatchCmd.Execute() }()
	joined := false
	defer func() {
		cancel()
		close(writer.release)
		if !joined {
			<-done
		}
	}()
	setup := cliDrainSetupContext(t)
	var live cliDrainWrite
	select {
	case live = <-writer.requests:
	case err := <-done:
		joined = true
		t.Fatalf("command exited before live output reached writer barrier: %v", err)
	case <-setup.Done():
		t.Fatalf("test deadline before live output reached writer barrier: %v", setup.Err())
	}
	select {
	case <-queued:
	case err := <-done:
		joined = true
		t.Fatalf("command exited before output queued behind writer barrier: %v", err)
	case <-setup.Done():
		t.Fatalf("test deadline before output queued behind writer barrier: %v", setup.Err())
	}
	cancel()
	cancelGuard := time.NewTimer(time.Second)
	defer cancelGuard.Stop()
	select {
	case <-live.ctx.Done():
	case <-cancelGuard.C:
		t.Fatal("live stdout write did not observe invocation cancellation")
	}
	shutdownGuard := time.NewTimer(executor.TerminalDrainBudget + time.Second)
	defer shutdownGuard.Stop()
	var deadline time.Time
	writes := 0
	for {
		select {
		case request := <-writer.requests:
			d, ok := request.ctx.Deadline()
			if !ok {
				t.Error("shutdown output has no deadline")
			} else if deadline.IsZero() {
				deadline = d
			} else if !d.Equal(deadline) {
				t.Errorf("shutdown write reset budget: %s != %s", d, deadline)
			}
			writes++
			close(request.accept)
		case err := <-done:
			joined = true
			var coded *DispatchExitError
			if !errors.As(err, &coded) || coded.Outcome != "interrupted" || commandExitCode(err) != 130 {
				t.Errorf("cancelled command outcome=%v; want interrupted/130", err)
			}
			if writes < 2 || cliTerminalCount(writer.text()) != 1 || !strings.Contains(writer.text(), "outcome=interrupted exit_code=130") {
				t.Errorf("shutdown ordering/outcome missing: writes=%d output=%s", writes, writer.text())
			}
			return
		case <-shutdownGuard.C:
			t.Fatal("queued output extended shutdown beyond one terminal drain budget")
		}
	}
}

func TestSingleShotOutputOutcomeDeadline(t *testing.T) {
	root, engine, _, _, deps := cliWorkflowFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine.outcome, engine.cancel = "interrupted", cancel
	installCLIFixtureTool(t, deps)
	writer := &cliDrainWriter{requests: make(chan cliDrainWrite, 512), release: make(chan struct{}), blockOutcome: true}
	tasksDispatchCmd.SetOut(writer)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	done := make(chan error, 1)
	go func() { done <- tasksDispatchCmd.Execute() }()
	joined := false
	defer func() {
		cancel()
		close(writer.release)
		if !joined {
			<-done
		}
	}()
	setup := cliDrainSetupContext(t)
	setupDone := setup.Done()
	var guard *time.Timer
	var drainExpired <-chan time.Time
	defer func() {
		if guard != nil {
			guard.Stop()
		}
	}()
	attempted := false
	for {
		select {
		case request := <-writer.requests:
			if deadline, ok := request.ctx.Deadline(); ok && guard == nil && ctx.Err() != nil {
				// beginShutdown creates this deadline once, at the real drain
				// boundary. Preserve time already spent draining before this write;
				// dispatch preparation and engine/Git setup precede that boundary.
				drainStart := deadline.Add(-executor.TerminalDrainBudget)
				guard = time.NewTimer(time.Until(drainStart.Add(executor.TerminalDrainBudget + 2*time.Second)))
				drainExpired = guard.C
				setupDone = nil
			}
			if strings.HasPrefix(request.text, "outcome=") {
				attempted = true
				if guard == nil {
					t.Fatal("terminal output reached writer without a cancellation drain deadline")
				}
				if !strings.Contains(request.text, "outcome=interrupted exit_code=130") {
					t.Errorf("wrong terminal attempted: %s", request.text)
				}
			}
			close(request.accept)
		case err := <-done:
			joined = true
			var coded *DispatchExitError
			if !errors.As(err, &coded) || coded.Outcome != "interrupted" || commandExitCode(err) != 130 {
				t.Errorf("undelivered interruption outcome=%v; want interrupted/130", err)
			}
			if !attempted || cliTerminalCount(writer.text()) != 0 {
				t.Errorf("terminal blocking control ineffective: attempted=%v output=%s", attempted, writer.text())
			}
			if err == nil || !strings.Contains(err.Error(), "outcome=interrupted exit_code=130") || !strings.Contains(err.Error(), "output") {
				t.Errorf("missing stderr-ready terminal delivery diagnostic: %v", err)
			}
			return
		case <-setupDone:
			t.Fatalf("test deadline before cancellation drain reached writer: %v", setup.Err())
		case <-drainExpired:
			t.Fatal("undeliverable terminal line exceeded one terminal drain budget")
		}
	}
}

func TestSingleShotOutputQueuedDeadline(t *testing.T) {
	root, engine, _, _, deps := cliWorkflowFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	engine.second = make(chan struct{})
	queued := make(chan struct{})
	installCLIDrainFixtureTool(t, deps, queued)
	writer := &cliDrainWriter{requests: make(chan cliDrainWrite, 512), release: make(chan struct{})}
	tasksDispatchCmd.SetOut(writer)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	done := make(chan error, 1)
	go func() { done <- tasksDispatchCmd.Execute() }()
	joined := false
	defer func() {
		cancel()
		close(writer.release)
		if !joined {
			<-done
		}
	}()
	setup := cliDrainSetupContext(t)
	select {
	case <-queued:
	case err := <-done:
		joined = true
		t.Fatalf("command exited before output queued behind writer barrier: %v", err)
	case <-setup.Done():
		t.Fatalf("test deadline before output queued behind writer barrier: %v", setup.Err())
	}
	cancel()
	guard := time.NewTimer(executor.TerminalDrainBudget + time.Second)
	defer guard.Stop()
	select {
	case err := <-done:
		joined = true
		var coded *DispatchExitError
		if !errors.As(err, &coded) || coded.Outcome != "interrupted" || commandExitCode(err) != 130 {
			t.Errorf("exhausted queue outcome=%v; want interrupted/130", err)
		}
		if err == nil || !strings.Contains(err.Error(), "outcome=interrupted exit_code=130") || !strings.Contains(err.Error(), "dropped_live_events=") || strings.Contains(err.Error(), "dropped_live_events=0") {
			t.Errorf("missing dropped-event fallback diagnostic: %v", err)
		}
		if cliTerminalCount(writer.text()) != 0 {
			t.Errorf("writer unexpectedly accepted output: %s", writer.text())
		}
	case <-guard.C:
		t.Fatal("queued stdout writes reset the shutdown deadline")
	}
}
