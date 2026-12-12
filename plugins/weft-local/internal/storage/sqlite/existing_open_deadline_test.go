package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin"
)

func TestExistingStoreMigrationHonorsRequestDeadline(t *testing.T) {
	store := newTestStore(t)
	if _, err := store.DB().Exec("UPDATE _weft_meta SET value='67' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	reachedMigration := false
	request := plugin.WithProgress(ctx, func(string) {
		// Backup has completed and the schema transaction is open. Keep it
		// there until the request expires.
		reachedMigration = true
		<-ctx.Done()
	})
	opened, err := NewWithContext(request, store.dbPath, store.projectRoot, false, WithExistingFile())
	if opened != nil {
		t.Cleanup(func() { _ = opened.Close() })
	}
	if !reachedMigration || opened != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("migration entered=%v, store opened=%v, err=%v", reachedMigration, opened != nil, err)
	}
	if version, err := storedSchemaVersion(t.Context(), store.DB()); err != nil || version != 67 {
		t.Fatalf("source schema version=%d, err=%v", version, err)
	}

	retry, err := NewWithContext(t.Context(), store.dbPath, store.projectRoot, false, WithExistingFile())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = retry.Close() })
}

func TestExistingStoreInitializationHonorsRequestDeadline(t *testing.T) {
	store := newTestStore(t)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	lock, err := sql.Open("sqlite", store.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := lock.Exec("PRAGMA journal_mode=DELETE; BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		opened, err := NewWithContext(ctx, store.dbPath, store.projectRoot, false, WithExistingFile())
		if opened != nil {
			_ = opened.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !IsRetryableBusy(err) && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("open with exclusive lock returned %v, want lock contention or deadline exceeded", err)
		}
	case <-time.After(time.Second):
		_, _ = lock.Exec("ROLLBACK") // Release the lock so the failing probe can exit.
		t.Fatalf("existing-file open still blocked one second into a 50 ms request: %v", <-done)
	}
	if _, err := lock.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	retryCtx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	opened, err := NewWithContext(retryCtx, store.dbPath, store.projectRoot, false, WithExistingFile())
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	var busyTimeout int
	if err := opened.DB().QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil || busyTimeout != 5000 {
		t.Fatalf("published connection busy_timeout=%d, err=%v", busyTimeout, err)
	}
}

func TestExistingStoreConcurrentInitializationWaitsForWriter(t *testing.T) {
	for _, tt := range []struct {
		name     string
		deadline time.Duration
		wantErr  error
	}{
		{name: "writer releases before deadline", deadline: 2 * time.Second},
		{name: "deadline expires before writer releases", deadline: 50 * time.Millisecond, wantErr: context.DeadlineExceeded},
		{name: "cancellable context without deadline"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := newTestStore(t)
			lockHeld, release := make(chan struct{}), make(chan struct{})
			releaseWriter := sync.OnceFunc(func() { close(release) })
			writerDone := make(chan error, 1)
			go func() {
				writer, err := NewWithContext(t.Context(), store.dbPath, store.projectRoot, false, WithExistingFile(),
					WithOpenInitializer(func(ctx context.Context, db *sql.DB) error {
						conn, err := db.Conn(ctx)
						if err != nil {
							return err
						}
						defer conn.Close()
						if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
							return err
						}
						close(lockHeld)
						<-release
						_, err = conn.ExecContext(ctx, "ROLLBACK")
						return err
					}))
				if writer != nil {
					err = errors.Join(err, writer.Close())
				}
				writerDone <- err
			}()
			select {
			case <-lockHeld:
			case err := <-writerDone:
				t.Fatalf("first opener failed to hold a writer lock: %v", err)
			}
			defer func() {
				releaseWriter()
				if err := <-writerDone; err != nil {
					t.Errorf("first opener: %v", err)
				}
			}()

			// Release the first opener while the second waits. For the short
			// deadline keep the writer locked until the second opener returns.
			if tt.wantErr == nil {
				timer := time.AfterFunc(300*time.Millisecond, releaseWriter)
				defer timer.Stop()
			}
			ctx := t.Context()
			if tt.deadline != 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.deadline)
				defer cancel()
			}
			start := time.Now()
			opened, err := NewWithContext(ctx, store.dbPath, store.projectRoot, false, WithExistingFile())
			elapsed := time.Since(start)
			if opened != nil {
				t.Cleanup(func() { _ = opened.Close() })
			}
			if tt.wantErr != nil {
				deadline, _ := ctx.Deadline()
				if opened != nil || !errors.Is(err, tt.wantErr) || time.Now().Before(deadline) || elapsed > 500*time.Millisecond {
					t.Fatalf("open with writer held returned %v after %v, want %v within 500 ms", err, elapsed, tt.wantErr)
				}
			} else if err != nil || opened == nil || ctx.Err() != nil {
				t.Fatalf("open should wait for the writer and succeed, returned %v after %v", err, elapsed)
			}
		})
	}
}

// Model the interval after the request deadline but before its timer runs.
// SQLite's native busy handler can finish in that interval.
func TestExistingStoreWriterDeadlineBeforeTimerDelivery(t *testing.T) {
	store := newTestStore(t)
	conn, err := store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
	}()

	ctx := walDeadline{Context: t.Context(), cutoff: time.Now().Add(50 * time.Millisecond)}
	opened, err := NewWithContext(ctx, store.dbPath, store.projectRoot, false, WithExistingFile())
	if opened != nil {
		defer opened.Close()
	}
	if opened != nil || !errors.Is(err, context.DeadlineExceeded) || time.Now().Before(ctx.cutoff) {
		t.Fatalf("writer held, deadline passed by %v, ctx.Err()=%v, opened=%t, err=%v", time.Since(ctx.cutoff), ctx.Err(), opened != nil, err)
	}
}

func TestExistingStoreRefusesPublicationBeforeTimerDelivery(t *testing.T) {
	store := newTestStore(t)
	ctx := walDeadline{Context: t.Context(), cutoff: time.Now().Add(50 * time.Millisecond)}
	opened, err := NewWithContext(ctx, store.dbPath, store.projectRoot, false, WithExistingFile(),
		WithOpenInitializer(func(context.Context, *sql.DB) error {
			time.Sleep(time.Until(ctx.cutoff))
			return nil
		}))
	if opened != nil {
		defer opened.Close()
	}
	if opened != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline passed by %v, ctx.Err()=%v, opened=%t, err=%v", time.Since(ctx.cutoff), ctx.Err(), opened != nil, err)
	}
}
