package sqlite

// DIAGNOSTIC: do not merge.
//
// TestDiagEarlyBusyLoop reproduces the setup of
// TestExistingStoreConcurrentInitializationWaitsForWriter/deadline_expires_before_writer_releases
// 200 times in one run: a first opener holds BEGIN IMMEDIATE through
// WithOpenInitializer while a second NewWithContext(WithExistingFile) runs with
// a 50 ms deadline. On GitHub Linux CI runners the second opener intermittently
// returns raw "database is locked (5) (SQLITE_BUSY)" before the deadline
// instead of context.DeadlineExceeded. This loop records every such early-busy
// iteration, the elapsed time, the remaining-to-deadline, the full error string
// and a histogram of diag-step labels so CI's failed-test log names the exact
// failing statement and the connection's SQLite transaction state. It passes
// (with a t.Logf summary) when no early-busy iteration occurs. Diagnostic-only;
// this branch is never merged.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDiagEarlyBusyLoop(t *testing.T) {
	const (
		iterations = 200
		openBudget = 50 * time.Millisecond
		iterGuard  = 2 * time.Second
		loopBudget = 55 * time.Second
	)
	dir := t.TempDir()
	// Capture the full label text (name + txn state + writes-before) of the
	// innermost diag-step segment: segments are separated by ": ", and a label
	// never contains a colon, so the last match is the innermost full label.
	labelRe := regexp.MustCompile(`diag-step=([^:]+)`)

	type sample struct {
		iter      int
		elapsed   time.Duration
		remaining time.Duration
		err       string
	}
	var (
		earlyBusy int
		deadlines int
		openedOK  int
		completed int
		maxEarly  time.Duration
		samples   []sample
		labelHits = map[string]int{}
	)

	loopStart := time.Now()
	for i := 0; i < iterations; i++ {
		if time.Since(loopStart) > loopBudget {
			t.Logf("stopping early after %d iterations (%v elapsed)", completed, time.Since(loopStart))
			break
		}
		completed++

		dbPath := filepath.Join(dir, fmt.Sprintf("diag-%03d.db", i))
		store, err := New(dbPath, dir, false)
		if err != nil {
			t.Fatalf("iteration %d: seeding store: %v", i, err)
		}

		lockHeld, release := make(chan struct{}), make(chan struct{})
		releaseWriter := sync.OnceFunc(func() { close(release) })
		writerDone := make(chan error, 1)
		go func() {
			writer, werr := NewWithContext(t.Context(), dbPath, dir, false, WithExistingFile(),
				WithOpenInitializer(func(ctx context.Context, db *sql.DB) error {
					conn, cerr := db.Conn(ctx)
					if cerr != nil {
						return cerr
					}
					defer conn.Close()
					if _, cerr := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); cerr != nil {
						return cerr
					}
					close(lockHeld)
					<-release
					_, cerr = conn.ExecContext(ctx, "ROLLBACK")
					return cerr
				}))
			if writer != nil {
				werr = errors.Join(werr, writer.Close())
			}
			writerDone <- werr
		}()
		select {
		case <-lockHeld:
		case werr := <-writerDone:
			_ = store.Close()
			t.Fatalf("iteration %d: writer failed to acquire BEGIN IMMEDIATE: %v", i, werr)
		}

		type openResult struct {
			opened *SQLiteStore
			err    error
		}
		ctx, cancel := context.WithTimeout(t.Context(), openBudget)
		deadline, _ := ctx.Deadline()
		start := time.Now()
		done := make(chan openResult, 1)
		go func() {
			opened, oerr := NewWithContext(ctx, dbPath, dir, false, WithExistingFile())
			done <- openResult{opened: opened, err: oerr}
		}()
		var (
			opened  *SQLiteStore
			openErr error
		)
		select {
		case res := <-done:
			opened, openErr = res.opened, res.err
		case <-time.After(iterGuard):
			releaseWriter()
			res := <-done
			opened, openErr = res.opened, res.err
			t.Errorf("iteration %d: second opener exceeded %v guard: %v", i, iterGuard, openErr)
		}
		elapsed := time.Since(start)
		remaining := time.Until(deadline)
		beforeDeadline := time.Now().Before(deadline)
		cancel()
		if opened != nil {
			_ = opened.Close()
		}
		releaseWriter()
		if werr := <-writerDone; werr != nil {
			_ = store.Close()
			t.Fatalf("iteration %d: writer returned: %v", i, werr)
		}
		_ = store.Close()

		switch {
		case openErr == nil:
			openedOK++
		case errors.Is(openErr, context.DeadlineExceeded) && !beforeDeadline:
			deadlines++
		default:
			earlyBusy++
			if elapsed > maxEarly {
				maxEarly = elapsed
			}
			for _, m := range labelRe.FindAllStringSubmatch(openErr.Error(), -1) {
				labelHits[strings.TrimSpace(m[1])]++
			}
			if len(samples) < 10 {
				samples = append(samples, sample{iter: i, elapsed: elapsed, remaining: remaining, err: openErr.Error()})
			}
		}
	}

	labels := make([]string, 0, len(labelHits))
	for label := range labelHits {
		labels = append(labels, label)
	}
	sort.Slice(labels, func(a, b int) bool {
		if labelHits[labels[a]] != labelHits[labels[b]] {
			return labelHits[labels[a]] > labelHits[labels[b]]
		}
		return labels[a] < labels[b]
	})

	var b strings.Builder
	fmt.Fprintf(&b, "iterations=%d completed=%d early-busy=%d deadline-exceeded=%d opened-ok=%d max-early-elapsed=%v loop-elapsed=%v\n",
		iterations, completed, earlyBusy, deadlines, openedOK, maxEarly, time.Since(loopStart))
	if len(labels) == 0 {
		b.WriteString("diag-step histogram: (none)\n")
	} else {
		b.WriteString("diag-step histogram:\n")
		for _, label := range labels {
			fmt.Fprintf(&b, "  %6d  %s\n", labelHits[label], label)
		}
	}
	for n, s := range samples {
		fmt.Fprintf(&b, "sample[%d] iter=%d elapsed=%v remaining-to-deadline=%v err=%s\n", n, s.iter, s.elapsed, s.remaining, s.err)
	}
	summary := b.String()

	t.Logf("TestDiagEarlyBusyLoop summary:\n%s", summary)
	if earlyBusy > 0 {
		t.Errorf("TestDiagEarlyBusyLoop observed %d early SQLITE_BUSY open(s) before the deadline:\n%s", earlyBusy, summary)
	}
}
