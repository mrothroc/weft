package cliartifact

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These are source contracts, not runtime evidence for Windows permission bits.
func TestReviewWindowsPrivateModes(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location unavailable")
	}
	for _, name := range []string{"source_git.go", "driver_delta.go"} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), name))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0700) {`) {
				t.Fatal("private_mode_refused: missing Windows-aware directory check")
			}
		})
	}
}

func reviewWaitForWaiter(t *testing.T, before int64) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for proofMetrics.keyWaits.Load() == before {
		select {
		case <-deadline.C:
			t.Fatal("proof waiter never entered")
		case <-tick.C:
		}
	}
}

func TestReviewProofPanic(t *testing.T) {
	var cache driverProofCache
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	entered, release := make(chan struct{}), make(chan struct{})
	leader := make(chan any, 1)
	go func() {
		defer func() { leader <- recover() }()
		_, _ = cache.acquire(ctx, "key", func(string) bool { return true }, func() (string, error) {
			close(entered)
			<-release
			panic("proof panic sentinel")
		})
	}()
	<-entered
	before := proofMetrics.keyWaits.Load()
	waiter := make(chan error, 1)
	go func() {
		_, err := cache.acquire(ctx, "key", func(string) bool { return true }, func() (string, error) { return "unexpected", nil })
		waiter <- err
	}()
	reviewWaitForWaiter(t, before)
	close(release)
	if got := <-leader; got != "proof panic sentinel" {
		t.Fatalf("panic not propagated: %v", got)
	}
	err := <-waiter
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("proof_panic_refused: waiter not released with proof failure: %v", err)
	}
	cache.mu.Lock()
	flights := len(cache.flights)
	cache.mu.Unlock()
	if flights != 0 {
		t.Fatal("proof_panic_refused: abandoned flight")
	}
	path, err := cache.acquire(ctx, "key", func(string) bool { return true }, func() (string, error) { return "recovered", nil })
	if err != nil || path != "recovered" {
		t.Fatalf("proof_panic_refused: later proof cannot retry: %q %v", path, err)
	}
}

func TestReviewProofLeaderCancellation(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			var cache driverProofCache
			var calls atomic.Int64
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			leaderCtx, cancelLeader := context.WithCancel(ctx)
			defer cancelLeader()
			entered, release := make(chan struct{}), make(chan struct{})
			prove := func() (string, error) {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
					if cause == context.DeadlineExceeded {
						return "", cause
					}
				}
				return "verified", nil
			}
			leader := make(chan error, 1)
			go func() {
				_, err := cache.acquire(leaderCtx, "key", func(string) bool { return true }, prove)
				leader <- err
			}()
			<-entered
			before := proofMetrics.keyWaits.Load()
			waiter := make(chan error, 1)
			go func() {
				path, err := cache.acquire(ctx, "key", func(string) bool { return true }, prove)
				if err == nil && path != "verified" {
					err = errors.New("wrong proof path")
				}
				waiter <- err
			}()
			reviewWaitForWaiter(t, before)
			if cause == context.Canceled {
				cancelLeader()
			}
			close(release)
			if err := <-leader; !errors.Is(err, cause) {
				t.Fatalf("leader: %v", err)
			}
			if err := <-waiter; err != nil {
				t.Fatalf("proof_context_refused: live waiter inherited leader failure: %v", err)
			}
			if n := calls.Load(); n != 2 {
				t.Fatalf("proof_context_refused: proves=%d want=2", n)
			}
		})
	}
}

func TestReviewCaptureErrorCleanup(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TMPDIR", directory)
	t.Setenv("TMP", directory)
	t.Setenv("TEMP", directory)
	// Refuse before launching Git, with a live context whose cleanup has not fired.
	t.Setenv("CC", " ")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := CaptureBuildContext(ctx, directory, "unused", nil)
	if err == nil || !strings.Contains(err.Error(), "unresolved compiler executable CC") {
		t.Fatalf("capture failure not reached: %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "weft-source-capture-") {
			t.Fatalf("capture_cleanup_refused: leaked %s with live context", entry.Name())
		}
	}
}
