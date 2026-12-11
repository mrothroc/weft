package sqlite

import (
	"context"
	"database/sql"
	"errors"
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
