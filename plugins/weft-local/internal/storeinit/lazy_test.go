package storeinit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type countedStore struct {
	storage.Store
	closes   atomic.Int32
	closeErr error
}

func (s *countedStore) Close() error { s.closes.Add(1); return s.closeErr }

func waitSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for lifecycle barrier")
	}
}

func cleanupHandle(t *testing.T, h *LazyHandle) {
	t.Helper()
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("cleanup handle: %v", err)
		}
	})
}

func assertRetry(t *testing.T, first error) {
	t.Helper()
	s := &countedStore{}
	calls, hooks := 0, 0
	h := NewLazyHandle(func() (storage.Store, error) {
		calls++
		if calls == 1 {
			return nil, first
		}
		return s, nil
	}, func(storage.Store) { hooks++ })
	cleanupHandle(t, h)
	if got, err := h.Resolve(); got != nil || err != first || hooks != 0 {
		t.Fatalf("failed attempt published success: %v %v hooks=%d", got, err, hooks)
	}
	got, err := h.Resolve()
	if err != nil {
		t.Fatalf("second resolve returned a latched transient error: %v", err)
	}
	if got != s || calls != 2 || hooks != 1 {
		t.Fatalf("retry result %v attempts=%d hooks=%d", got, calls, hooks)
	}
	if again, err := h.Resolve(); err != nil || again != s || calls != 2 || hooks != 1 {
		t.Fatalf("successful store not cached: %v attempts=%d hooks=%d", err, calls, hooks)
	}
}

func TestLazyHandle_TransientThenSuccess(t *testing.T) {
	for _, message := range []string{"database is locked", "ordinary I/O failure"} {
		t.Run(message, func(t *testing.T) { assertRetry(t, errors.New(message)) })
	}
}

func TestLazyHandle_MigrationFailureThenSuccess(t *testing.T) {
	assertRetry(t, fmt.Errorf("plugin cohabitation migrations: %w", errors.New("ledger unavailable")))
}

func TestLazyHandle_FatalLatch(t *testing.T) {
	for _, fatal := range []error{&sqlite.IncompatibleDatabaseError{}, &sqlite.SchemaVersionMismatchError{Have: sqlite.SchemaVersion + 1, Want: sqlite.SchemaVersion}} {
		for _, wrapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%T/wrapped=%t", fatal, wrapped), func(t *testing.T) {
				original := fatal
				if wrapped {
					original = fmt.Errorf("open: %w", fatal)
				}
				calls, hooks := 0, 0
				h := NewLazyHandle(func() (storage.Store, error) { calls++; return nil, original }, func(storage.Store) { hooks++ })
				cleanupHandle(t, h)
				for i := 0; i < 3; i++ {
					s, err := h.Resolve()
					var incompatible *sqlite.IncompatibleDatabaseError
					var mismatch *sqlite.SchemaVersionMismatchError
					if s != nil || err != original || (!errors.As(err, &incompatible) && !errors.As(err, &mismatch)) {
						t.Fatalf("fatal error lost: %v %v", s, err)
					}
				}
				if calls != 1 || hooks != 0 {
					t.Fatalf("fatal attempts=%d hooks=%d", calls, hooks)
				}
				if err := h.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := h.Resolve(); !errors.Is(err, ErrClosed) {
					t.Fatalf("Close did not override fatal latch: %v", err)
				}
			})
		}
	}
}

func TestLazyHandle_ConcurrentFirstAccess(t *testing.T) {
	for _, blockCallback := range []bool{false, true} {
		t.Run(fmt.Sprintf("callback=%t", blockCallback), func(t *testing.T) {
			const n = 16
			s := &countedStore{}
			var calls, hooks atomic.Int32
			entered, release := make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			h := NewLazyHandle(func() (storage.Store, error) {
				calls.Add(1)
				if !blockCallback {
					close(entered)
					<-release
				}
				return s, nil
			}, func(storage.Store) {
				hooks.Add(1)
				if blockCallback {
					close(entered)
					<-release
				}
			})
			cleanupHandle(t, h)
			start := make(chan struct{})
			finished := make(chan struct{}, n)
			results := make([]storage.Store, n)
			errs := make([]error, n)
			var ready, done sync.WaitGroup
			ready.Add(n)
			done.Add(n)
			for i := range results {
				go func(i int) {
					defer done.Done()
					ready.Done()
					<-start
					results[i], errs[i] = h.Resolve()
					finished <- struct{}{}
				}(i)
			}
			ready.Wait()
			close(start)
			waitSignal(t, entered)
			select {
			case <-finished:
				t.Fatal("resolver returned before initialization publication")
			default:
			}
			close(release)
			completed := make(chan struct{})
			go func() { done.Wait(); close(completed) }()
			waitSignal(t, completed)
			for i := range results {
				if errs[i] != nil || results[i] != s {
					t.Fatalf("caller %d: %v %v", i, results[i], errs[i])
				}
			}
			if calls.Load() != 1 || hooks.Load() != 1 {
				t.Fatalf("successful init attempts=%d callbacks=%d, want one each", calls.Load(), hooks.Load())
			}
		})
	}
}

func TestLazyHandle_ConcurrentTransientRecovery(t *testing.T) {
	const n = 16
	s := &countedStore{}
	transient := errors.New("first attempt failed")
	var calls, hooks, active atomic.Int32
	h := NewLazyHandle(func() (storage.Store, error) {
		if active.Add(1) != 1 {
			t.Error("overlapping open attempts")
		}
		defer active.Add(-1)
		if calls.Add(1) == 1 {
			return nil, transient
		}
		return s, nil
	}, func(storage.Store) { hooks.Add(1) })
	cleanupHandle(t, h)
	start := make(chan struct{})
	results := make([]storage.Store, n)
	errs := make([]error, n)
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	for i := range results {
		go func(i int) { defer done.Done(); ready.Done(); <-start; results[i], errs[i] = h.Resolve() }(i)
	}
	ready.Wait()
	close(start)
	done.Wait()
	failures := 0
	for i := range results {
		if errs[i] == transient && results[i] == nil {
			failures++
			continue
		}
		if errs[i] != nil || results[i] != s {
			t.Fatalf("caller %d: %v %v", i, results[i], errs[i])
		}
	}
	if failures != 1 || calls.Load() != 2 || hooks.Load() != 1 {
		t.Fatalf("serialized recovery failures=%d attempts=%d hooks=%d", failures, calls.Load(), hooks.Load())
	}
}

func TestLazyHandle_CloseBeforeOpen(t *testing.T) {
	calls, hooks := 0, 0
	h := NewLazyHandle(func() (storage.Store, error) { calls++; return &countedStore{}, nil }, func(storage.Store) { hooks++ })
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := h.Resolve(); s != nil || !errors.Is(err, ErrClosed) {
		t.Fatalf("closed resolution %v %v", s, err)
	}
	if calls != 0 || hooks != 0 {
		t.Fatalf("closed-before-open attempts=%d hooks=%d", calls, hooks)
	}
}

func TestLazyHandle_CloseDuringOpen(t *testing.T) {
	s := &countedStore{}
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	h := NewLazyHandle(func() (storage.Store, error) { close(entered); <-release; return s, nil }, nil)
	resolved, closed := make(chan struct{}), make(chan struct{})
	var resolveErr, closeErr error
	go func() { _, resolveErr = h.Resolve(); close(resolved) }()
	waitSignal(t, entered)
	closing := make(chan struct{})
	go func() { close(closing); closeErr = h.Close(); close(closed) }()
	waitSignal(t, closing)
	select {
	case <-closed:
		t.Fatal("Close completed during open")
	default:
	}
	close(release)
	waitSignal(t, resolved)
	waitSignal(t, closed)
	if resolveErr != nil || closeErr != nil || s.closes.Load() != 1 {
		t.Fatalf("close during open: resolve=%v close=%v count=%d", resolveErr, closeErr, s.closes.Load())
	}
	if _, err := h.Resolve(); !errors.Is(err, ErrClosed) {
		t.Fatalf("opened handle not terminal: %v", err)
	}
	if err := h.Close(); err != nil || s.closes.Load() != 1 {
		t.Fatalf("repeated close: %v count=%d", err, s.closes.Load())
	}
}

func TestLazyHandle_TerminalClose(t *testing.T) {
	for _, state := range []string{"success", "transient", "fatal", "close-error"} {
		t.Run(state, func(t *testing.T) {
			s := &countedStore{}
			calls := 0
			closeFailure := errors.New("close failed")
			if state == "close-error" {
				s.closeErr = closeFailure
			}
			h := NewLazyHandle(func() (storage.Store, error) {
				calls++
				switch state {
				case "transient":
					return nil, errors.New("ordinary failure")
				case "fatal":
					return nil, &sqlite.IncompatibleDatabaseError{}
				}
				return s, nil
			}, nil)
			_, openErr := h.Resolve()
			if (state == "success" || state == "close-error") && openErr != nil {
				t.Fatal(openErr)
			}
			err := h.Close()
			if state == "close-error" {
				if err != closeFailure {
					t.Fatalf("close error = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			const n = 16
			start := make(chan struct{})
			var ready, done sync.WaitGroup
			ready.Add(n)
			done.Add(n)
			for i := 0; i < n; i++ {
				go func() {
					defer done.Done()
					ready.Done()
					<-start
					if err := h.Close(); err != nil {
						t.Errorf("repeated close: %v", err)
					}
				}()
			}
			ready.Wait()
			close(start)
			done.Wait()
			for i := 0; i < 3; i++ {
				if got, err := h.Resolve(); got != nil || !errors.Is(err, ErrClosed) {
					t.Fatalf("terminal resolution %v %v", got, err)
				}
			}
			wantCloses := int32(0)
			if state == "success" || state == "close-error" {
				wantCloses = 1
			}
			if calls != 1 || s.closes.Load() != wantCloses {
				t.Fatalf("terminal attempts=%d closes=%d want=%d", calls, s.closes.Load(), wantCloses)
			}
		})
	}
}

func TestLazyHandle_ConcurrentClose(t *testing.T) {
	s := &countedStore{}
	h := NewLazyHandle(func() (storage.Store, error) { return s, nil }, nil)
	if _, err := h.Resolve(); err != nil {
		t.Fatal(err)
	}
	const n = 16
	start := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(n)
	done.Add(n)
	for i := 0; i < n; i++ {
		go func() {
			defer done.Done()
			ready.Done()
			<-start
			if err := h.Close(); err != nil {
				t.Errorf("concurrent Close: %v", err)
			}
		}()
	}
	ready.Wait()
	close(start)
	done.Wait()
	if s.closes.Load() != 1 {
		t.Fatalf("concurrent underlying closes=%d, want 1", s.closes.Load())
	}
	if _, err := h.Resolve(); !errors.Is(err, ErrClosed) {
		t.Fatalf("concurrent closure not terminal: %v", err)
	}
}

func TestExistingReadDeadlineWhileFirstOpenIsInProgress(t *testing.T) {
	entered, resume := make(chan struct{}), make(chan struct{})
	store := &countedStore{}
	var published atomic.Int32
	h := NewLazyHandleContext(func(context.Context) (storage.Store, error) {
		close(entered)
		<-resume
		return store, nil
	}, func(storage.Store) { published.Add(1) })
	done := make(chan error, 1)
	go func() { _, err := h.Resolve(); done <- err }()
	defer func() {
		close(resume)
		if err := <-done; err != nil {
			t.Error(err)
		}
		if got := published.Load(); got != 1 {
			t.Errorf("publications=%d", got)
		}
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	}()
	waitSignal(t, entered)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	reader := make(chan error, 1)
	go func() {
		_, err := h.ResolveRead(ctx, "unused", AbsentReadPolicy{})
		reader <- err
	}()
	select {
	case err := <-reader:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cold wait returned %v, want deadline exceeded", err)
		}
	case <-time.After(time.Second):
		t.Fatal("existing-store reader still blocked one second into a 50 ms request")
	}
	if published.Load() != 0 {
		t.Fatal("store published before opener returned")
	}
}
