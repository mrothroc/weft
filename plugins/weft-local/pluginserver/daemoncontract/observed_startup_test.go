//go:build darwin || linux

package daemoncontract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/mcp"

	"sync/atomic"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"

	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

var startupFencedError = daemonproto.ErrorWithKind("CONFLICT", "fixture acquisition fenced", daemonproto.ErrorKindLifecycleFenced)

type startupCounts struct{ releases, nacks, acceptedNacks, fails, acceptedFails, acks, taskWrites int }

// Release and terminal reporting share the same authority, as on the provider.
type startupLedger struct {
	mu          sync.Mutex
	lease       daemon.WorkLease
	root, phase string
	ready       bool
	attempt     int
	offset      time.Duration
	counts      startupCounts
}

func (l *startupLedger) Lease(_ context.Context, _ daemon.FrontierWindow) (daemon.WorkLease, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready {
		return daemon.WorkLease{}, daemon.ErrNoWork
	}
	l.ready = false
	l.attempt++
	key := fmt.Sprint(l.attempt)
	l.lease = daemon.WorkLease{AcquisitionID: "acquisition-" + key, Generation: key, ProviderNamespace: "fixture", RepoRoot: l.root, LeaseToken: "lease-" + key, Item: daemon.WorkItem{Key: "item", Kind: "task"}, Attempt: l.attempt, ExpiresAt: time.Now().Add(time.Minute)}
	l.phase = "active"
	return l.lease, nil
}
func (l *startupLedger) valid(ctx context.Context, token string) bool {
	a, ok := queuecontract.AcquisitionFromContext(ctx)
	return ok && ctx.Err() == nil && a.LeaseToken == token && token == l.lease.LeaseToken && a.AcquisitionID == l.lease.AcquisitionID && a.Generation == l.lease.Generation && a.RepoRoot == l.root && a.ProviderNamespace == l.lease.ProviderNamespace && a.Item.Key == "item" && l.phase == "active" && time.Now().Add(l.offset).Before(l.lease.ExpiresAt)
}
func (l *startupLedger) Extend(ctx context.Context, token string, by time.Duration) (time.Time, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.valid(ctx, token) {
		return time.Time{}, startupFencedError
	}
	l.lease.ExpiresAt = l.lease.ExpiresAt.Add(by)
	return l.lease.ExpiresAt, nil
}
func (l *startupLedger) Fail(ctx context.Context, token, _ string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts.fails++
	if !l.valid(ctx, token) {
		return startupFencedError
	}
	l.counts.acceptedFails++
	l.phase = "settled"
	l.ready = false
	return nil
}
func (l *startupLedger) nack(ctx context.Context, token string) error {
	if !l.valid(ctx, token) {
		return startupFencedError
	}
	l.counts.acceptedNacks++
	l.phase = "released"
	l.ready = true
	return nil
}
func (l *startupLedger) Nack(ctx context.Context, token, _ string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts.nacks++
	return l.nack(ctx, token)
}
func (l *startupLedger) Release(ctx context.Context, key string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts.releases++
	if key != "item" {
		return startupFencedError
	}
	return l.nack(ctx, l.lease.LeaseToken)
}
func (l *startupLedger) Ack(context.Context, string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts.acks++
	return errors.New("unexpected ack")
}
func (l *startupLedger) unexpectedTaskWrite() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counts.taskWrites++
	return errors.New("unexpected task write")
}
func (l *startupLedger) LogProgress(context.Context, string, int, string) error {
	return l.unexpectedTaskWrite()
}
func (l *startupLedger) CompleteTask(context.Context, string, string) error {
	return l.unexpectedTaskWrite()
}
func (l *startupLedger) FailTask(context.Context, string, string) error {
	return l.unexpectedTaskWrite()
}
func (l *startupLedger) PauseTask(context.Context, string) error { return l.unexpectedTaskWrite() }
func (l *startupLedger) snapshot() (startupCounts, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts, l.ready
}

func TestObservedStartupLifecycleFixtureReleaseFencesFail(t *testing.T) {
	t.Parallel()
	l := &startupLedger{root: t.TempDir(), ready: true}
	lease, err := l.Lease(t.Context(), daemon.FrontierWindow{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := queuecontract.WithAcquisition(t.Context(), lease)
	if err := l.Release(ctx, "item"); err != nil {
		t.Fatal(err)
	}
	if err := l.Fail(ctx, lease.LeaseToken, "fixture"); !errors.Is(err, startupFencedError) {
		t.Fatal("released authority accepted Fail", err)
	}
	c, ready := l.snapshot()
	if c.releases != 1 || c.acceptedNacks != 1 || c.acceptedFails != 0 || !ready {
		t.Fatalf("release did not revoke/requeue: %+v %v", c, ready)
	}
	fresh, err := l.Lease(t.Context(), daemon.FrontierWindow{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Fail(queuecontract.WithAcquisition(t.Context(), fresh), fresh.LeaseToken, "fixture"); err != nil {
		t.Fatal(err)
	}
	c, ready = l.snapshot()
	if c.acceptedFails != 1 || ready {
		t.Fatalf("fresh live Fail refused: %+v", c)
	}
}

type observedStartup struct {
	executor.Executor
	ready       <-chan struct{}
	cause       error
	afterReady  func(context.Context)
	beforeStart bool
	calls       int
	last        error
	evidence    execproc.ProcessEvidence
}

func (*observedStartup) BeforeStart(context.Context, string) error               { return nil }
func (*observedStartup) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (e *observedStartup) Finished(_ context.Context, p execproc.ProcessEvidence) error {
	e.evidence = p
	return nil
}
func (e *observedStartup) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	select {
	case <-e.ready:
		if e.afterReady != nil {
			e.afterReady(ctx)
		}
		return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, e.cause
	case <-ctx.Done():
		return execproc.ProcessIdentity{}, ctx.Err()
	}
}
func (*observedStartup) Census(context.Context) ([]execproc.ProcessIdentity, error) { return nil, nil }
func (e *observedStartup) Execute(ctx context.Context, workspace string, q *executor.Quest) (<-chan executor.Event, error) {
	e.calls++
	if e.beforeStart {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, e), e)
	ch, err := e.Executor.Execute(ctx, workspace, q)
	e.last = err
	return ch, err
}

// A scheduler-produced execution uses the worker's existing inspection/loss
// protocol. No local daemon compensates or consumes its event stream.
func TestDispatchObservedStdioStartupDoesNotRetry(t *testing.T) {
	for _, mode := range []string{"live", "deadline_cause", "transient_cause", "shutdown", "lost_owner", "provider_fenced"} {
		t.Run(mode, func(t *testing.T) {
			f := newNativeProducerFixture(t)
			id := f.task("observed launch")
			fencedDB, err := sql.Open("sqlite", filepath.Join(f.root, ".weft", "sdlc.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := fencedDB.Close(); err != nil {
					t.Error(err)
				}
			})
			f.workflow()
			f.pass(1)
			backend, lease, authority := f.clockedLease(t, nil)
			lossAuthority := &observedStartupAuthority{nativeClockAuthority: authority, lease: *lease}
			ready, signal := executortest.ReadinessTimeout(t)
			marker := filepath.Join(t.TempDir(), "effects")
			binary := filepath.Join(t.TempDir(), "engine")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf x >> '"+marker+"'\n"+ready)
			input := &observedStartup{Executor: stdio.NewStdioExecutor(binary), ready: signal(0), cause: context.Canceled}
			cancelReady := make(chan context.CancelFunc, 1)
			switch mode {
			case "deadline_cause":
				input.cause = context.DeadlineExceeded
			case "transient_cause":
				input.cause = errors.New("429 overloaded")
			case "shutdown":
				input.afterReady = func(context.Context) { (<-cancelReady)() }
			case "lost_owner":
				input.afterReady = func(ctx context.Context) { lossAuthority.revoked.Store(true); <-ctx.Done() }
			}
			var attempts, accepted, preliminary int
			f.wire = func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
				switch method {
				case daemonproto.MethodSchedulerNack, daemonproto.MethodSchedulerFail, daemonproto.MethodTaskReleaseClaim, daemonproto.MethodTaskFail:
					preliminary++
				case daemonproto.MethodWorkerFail, daemonproto.MethodWorkerComplete, daemonproto.MethodWorkerEscalate:
					attempts++
					if mode == "provider_fenced" {
						if _, err := fencedDB.ExecContext(ctx, "UPDATE task_queue SET lease_generation=lease_generation+1 WHERE task_id=?", id); err != nil {
							return nil, err
						}
					}
				}
				data, err := next(ctx, method, raw)
				if err == nil && (method == daemonproto.MethodWorkerFail || method == daemonproto.MethodWorkerEscalate || method == daemonproto.MethodWorkerComplete) {
					accepted++
				}
				return data, err
			}
			cancel, done := f.runOnce(t, backend, lease, lossAuthority, nativeEventRuntime(t, input), &nativeRetryGate{})
			cancelReady <- cancel
			out := nativeAwait(t, done)
			var observation *execproc.ProcessObservationError
			if !errors.As(input.last, &observation) || !errors.Is(input.last, input.cause) {
				t.Fatalf("startup cause lost: %v", input.last)
			}
			if preliminary != 0 {
				t.Fatalf("uncertain launch compensated: %d", preliminary)
			}
			switch mode {
			case "shutdown", "lost_owner":
				if attempts != 0 || accepted != 0 || out.observation.Terminal.Confirmed {
					t.Fatalf("stopped/lost authority reported: %d/%d %+v %v", attempts, accepted, out.observation.Terminal, out.err)
				}
			case "provider_fenced":
				if attempts != 1 || accepted != 0 || out.observation.Terminal.Confirmed {
					t.Fatalf("fenced terminal accepted: %d/%d %+v", attempts, accepted, out.observation.Terminal)
				}
			default:
				if attempts != 1 || accepted != 1 || !out.observation.Terminal.Confirmed || out.observation.Terminal.Kind != coreexec.TerminalReportEscalate {
					t.Fatalf("inspection lost single owner: %d/%d %+v %v", attempts, accepted, out.observation.Terminal, out.err)
				}
			}
			if next, err := backend.LeaseTask(t.Context()); next != nil || !errors.Is(err, coreexec.ErrNoTasks) {
				t.Fatalf("uncertain attempt requeued: %+v %v", next, err)
			}
			data, err := os.ReadFile(marker)
			if err != nil || string(data) != "x" || input.calls != 1 {
				t.Fatalf("launch repeated: effects=%q calls=%d err=%v", data, input.calls, err)
			}
			if !input.evidence.Joined || input.evidence.DrainKnown {
				t.Fatalf("false drain: %+v", input.evidence)
			}
		})
	}
}

// Bootstrap renewal still uses the real provider. Child readiness then releases
// a typed authoritative revocation through the public worker leaser seam; it
// never tries to acquire a second SQLite writer inside the launch admission.
type observedStartupAuthority struct {
	*nativeClockAuthority
	lease   coreexec.TaskLease
	revoked atomic.Bool
}

func (a *observedStartupAuthority) RenewLease(ctx context.Context, ref coreexec.LeaseRef) (worker.LeaseRenewal, error) {
	if a.revoked.Load() {
		return worker.LeaseRenewal{}, &coreexec.LeaseLostError{Loss: coreexec.LeaseLoss{ExecutionID: a.lease.ExecutionID, TaskID: a.lease.TaskID, Lease: ref, Reason: coreexec.LeaseLossOwnerMismatch, ObservedAt: time.Now().UTC()}, Err: errors.New("fixture owner revoked after child readiness")}
	}
	return a.nativeClockAuthority.RenewLease(ctx, ref)
}
