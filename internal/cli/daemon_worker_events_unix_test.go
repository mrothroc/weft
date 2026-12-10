//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
)

func TestWorkerEventWriterNonblocking(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	before := dispatchTestFileFlags(t, w)
	write, closeWriter := workerEventWriter(w)
	if write == nil {
		t.Fatal("pollable pipe presentation was disabled")
	}
	full := false
	for range 1024 {
		_, err = write(make([]byte, 4096))
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
			full = true
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !full {
		t.Fatal("pipe pressure control failed")
	}
	if err := closeWriter(); err != nil {
		t.Fatal(err)
	}
	if got := dispatchTestFileFlags(t, w); got&dispatchFileFlagMask != before&dispatchFileFlagMask {
		t.Fatalf("borrowed flags changed: before=%d after=%d", before, got)
	}
	if _, err := w.Stat(); err != nil {
		t.Fatalf("borrowed writer closed: %v", err)
	}
	file, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if write, closeWriter := workerEventWriter(file); write != nil || closeWriter != nil {
		t.Fatal("blocking regular output was enabled")
	}
}

const workerObserverWorkflow = `process: {name: observer-fixture}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checking, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checking]}
 - {from: checking, to: [delivered]}
`

type workerObserverBackend struct {
	*inventoryLeaseBackend
	stateEntered chan struct{}
	stateRelease <-chan struct{}
	closed       chan struct{}
	stateOnce    sync.Once
}

func (b *workerObserverBackend) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	lease, err := b.inventoryLeaseBackend.LeaseTask(ctx)
	if lease != nil {
		lease.Workflow = &executor.WorkflowSpec{ProcessYAML: workerObserverWorkflow}
	}
	return lease, err
}

func (b *workerObserverBackend) EnterWorkflowState(context.Context, string, string, string) error {
	if b.stateEntered != nil {
		b.stateOnce.Do(func() { close(b.stateEntered); <-b.stateRelease })
	}
	return nil
}

func (b *workerObserverBackend) Close() error {
	if b.closed != nil {
		close(b.closed)
	}
	return nil
}

type workerObserverEngine struct {
	mu      sync.Mutex
	visits  map[string]int
	entered chan string
	release <-chan struct{}
}

func (e *workerObserverEngine) Execute(ctx context.Context, lease executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	e.visits[lease.TaskID]++
	first := e.visits[lease.TaskID] == 1
	e.mu.Unlock()
	if first {
		e.entered <- lease.TaskID
		select {
		case <-e.release:
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	}
	return gate.StageOutput{Data: "fixture completed"}, nil
}

func TestWorkerEventObserverTwoLeasesSurviveOutputFailure(t *testing.T) {
	for _, mode := range []string{"full-pipe", "broken-pipe"} {
		t.Run(mode, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close(); _ = w.Close() }()
			if mode == "broken-pipe" {
				_ = r.Close()
			} else {
				write, closeWriter := workerEventWriter(w)
				if write == nil {
					t.Fatal("nonblocking writer missing")
				}
				for range 1024 {
					_, err = write(make([]byte, 4096))
					if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
						break
					}
				}
				if err := closeWriter(); err != nil {
					t.Fatal(err)
				}
			}
			b := &workerObserverBackend{inventoryLeaseBackend: &inventoryLeaseBackend{completed: make(chan string, 3), failures: make(chan string, 3)}}
			release := make(chan struct{})
			e := &workerObserverEngine{visits: make(map[string]int), entered: make(chan string, 3), release: release}
			loop := worker.NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) { return e, nil }, inventoryLeaseProvisioner{root: t.TempDir()}, nil, worker.WorkerIdentity{}, 2, time.Millisecond, time.Millisecond)
			o := installWorkerEventObserver(loop, w)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			done := make(chan error, 1)
			go func() { done <- loop.Run(ctx) }()
			defer func() { cancel(); <-done; _ = o.Close() }()
			for range 2 {
				select {
				case <-e.entered:
				case failure := <-b.failures:
					t.Fatal(failure)
				case <-ctx.Done():
					t.Fatal("two concurrent leases did not reach first work state")
				}
			}
			if got := b.next.Load(); got != 2 {
				t.Fatalf("leased beyond capacity before release: %d", got)
			}
			close(release)
			for range 3 {
				select {
				case <-b.completed:
				case failure := <-b.failures:
					t.Fatal(failure)
				case <-ctx.Done():
					t.Fatal("output failure stopped work or third-task admission")
				}
			}
			e.mu.Lock()
			for task, visits := range e.visits {
				if visits != 2 {
					t.Errorf("%s ran %d states, want 2", task, visits)
				}
			}
			e.mu.Unlock()
			cancel()
			// Acknowledged worker drain precedes reading presentation totals.
			if err := o.Close(); err != nil || o.dropped.Load() == 0 {
				t.Fatalf("missing positive output-failure witness: dropped=%d err=%v", o.dropped.Load(), err)
			}
		})
	}
}

func TestWorkerEventObserverAcrossRunReturn(t *testing.T) {
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	b := &workerObserverBackend{inventoryLeaseBackend: &inventoryLeaseBackend{completed: make(chan string, 3), failures: make(chan string, 3)}, stateEntered: make(chan struct{}), stateRelease: release, closed: make(chan struct{})}
	e := &workerObserverEngine{visits: make(map[string]int), entered: make(chan string, 3), release: release}
	loop := worker.NewWorkerLoop(b, b, b, func(string) (executor.RuntimeEngine, error) { return e, nil }, inventoryLeaseProvisioner{root: t.TempDir()}, nil, worker.WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
	var writes atomic.Int32
	o := newWorkerEventObserver(func(p []byte) (int, error) { writes.Add(1); return len(p), nil }, func() error { return nil }, 1)
	loop.SetRunEventObserver(o.wrap)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	awaitWorkerObserver(t, b.stateEntered)
	cancel()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "drain unconfirmed") {
			t.Fatalf("expected actual asynchronous unconfirmed drain return: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("Run did not preserve its shutdown bound")
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	awaitWorkerObserver(t, b.closed)
	if writes.Load() != 0 {
		t.Fatal("physical delivery returning after Run wrote through sealed observer")
	}
}
