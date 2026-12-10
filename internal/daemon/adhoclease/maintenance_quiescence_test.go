//go:build darwin || linux

package adhoclease_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func quiescenceReason(t *testing.T, err error, want string) {
	t.Helper()
	var refusal *adhoclease.MaintenanceQuiescenceError
	if !errors.As(err, &refusal) || refusal.Reason != want {
		t.Fatalf("want typed %s, got %v", want, err)
	}
}
func observeClear(t *testing.T, f *fixture) string {
	t.Helper()
	calls := 0
	digest := ""
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	err := adhoclease.WithMaintenanceQuiescence(ctx, f.config, func(v adhoclease.MaintenanceQuiescence) error {
		calls++
		digest = v.EvidenceDigest
		if !v.Clear || !daemonproto.ValidLifecycleDigest(digest) {
			t.Fatal("incomplete clear observation", v)
		}
		return nil
	})
	if err != nil || calls != 1 {
		t.Fatal("complete native observation did not clear", calls, err)
	}
	return digest
}
func TestMaintenanceQuiescenceClearAndLive(t *testing.T) {
	f := newFixture(t)
	before := observeClear(t, f)
	if next := observeClear(t, f); next != before {
		t.Fatal("stable evidence changed", before, next)
	}
	g := f.grant(t)
	called := false
	err := adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error { called = true; return nil })
	quiescenceReason(t, err, "grants_active")
	if called {
		t.Fatal("live grant certified")
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if next := observeClear(t, f); next == before {
		t.Fatal("native evidence change not hashed")
	}
}
func TestMaintenanceQuiescenceRealContentionBound(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "timeout"
		if cancelled {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			writer, err := f.db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Close() }()
			if _, err := writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = writer.ExecContext(context.Background(), "ROLLBACK") }()
			readerDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(f.config.Path)+"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = readerDB.Close() }()
			reader, err := readerDB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Rollback() }()
			var marker string
			if err := reader.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&marker); err != nil {
				t.Fatal(err)
			}
			probe, err := f.db.Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			_, busy := probe.ExecContext(t.Context(), "BEGIN IMMEDIATE")
			if busy == nil {
				_, _ = probe.ExecContext(t.Context(), "ROLLBACK")
				t.Fatal("held SQLite writer did not exclude competing writer")
			}
			var sqliteCode interface{ Code() int }
			if !errors.As(busy, &sqliteCode) || sqliteCode.Code()&255 != 5 {
				t.Fatal("expected real SQLite BUSY contention", busy)
			}
			if err := probe.Close(); err != nil {
				t.Fatal(err)
			}
			lock, err := os.OpenFile(filepath.Join(f.config.IssuerDirectory, "continuity.lock"), os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Close() }()
			if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = unix.Flock(int(lock.Fd()), unix.LOCK_UN) }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			done := make(chan error, 1)
			started := time.Now()
			waits := 0
			go func() {
				done <- adhoclease.ObserveMaintenanceForTest(ctx, f.config, func(adhoclease.MaintenanceQuiescence) error { return errors.New("certified despite held native lock") }, nil, nil, func() {
					waits++
					if cancelled {
						cancel()
					}
				})
			}()
			select {
			case err := <-done:
				quiescenceReason(t, err, "exclusion_unavailable")
				if !cancelled && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("private acquisition deadline not observed", err)
				}
			case <-time.After(time.Second):
				cancel()
				<-done
				t.Fatal("observation exceeded native contention bound")
			}
			if waits == 0 {
				t.Fatal("real native lock wait was not reached")
			}
			if time.Since(started) > time.Second {
				t.Fatal("unbounded observation")
			}
		})
	}
}
