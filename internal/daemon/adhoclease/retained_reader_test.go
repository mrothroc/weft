package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRetainEnrollmentReaderPinsAndReleases proves the pinned reader is
// installed once, reused by a second retain, deactivated on release, and safe
// to close twice. The end-to-end physical pin (one live daemon.db connection
// across the old gap) is asserted by the overlay census in
// TestAdhocDispatchRecoveryRace.
func TestRetainEnrollmentReaderPinsAndReleases(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, release, err := RetainEnrollmentReader(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	held := retainedEnrollmentReader(ctx, path)
	if held == nil {
		t.Fatal("retained reader was not installed")
	}
	if held.conn == nil || held.db == nil {
		t.Fatal("retained reader has no pinned physical connection")
	}
	// A second retain for the same path is a no-op reuse, not a second pin.
	again, releaseAgain, err := RetainEnrollmentReader(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if again.Value(enrollmentReaderKey{}) != held {
		t.Fatal("second retain opened a replacement pin")
	}
	if err := releaseAgain(); err != nil {
		t.Fatalf("no-op release: %v", err)
	}
	// Releasing deactivates; later borrows fall back instead of using a closed conn.
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if retainedEnrollmentReader(ctx, path) != nil {
		t.Fatal("reader remained active after release")
	}
	if err := release(); err != nil {
		t.Fatalf("release must be idempotent: %v", err)
	}
}

// TestRetainEnrollmentReaderTypesBoundedBusy holds an exclusive writer past the
// retained reader's existing busy_timeout(5000) and requires the retention open
// to surface the typed retryable busy kind, not raw "database is locked (5)".
func TestRetainEnrollmentReaderTypesBoundedBusy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.db")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := writer.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	if _, err = writer.Exec("CREATE TABLE _dispatch_admission_meta(key TEXT PRIMARY KEY, value TEXT)"); err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = writer.Exec("ROLLBACK") }()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, _, err = RetainEnrollmentReader(ctx, path)
	if err == nil {
		t.Fatal("retained reader did not surface the bounded busy contention")
	}
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != "adhoc_enrollment_preparation_busy" {
		t.Fatalf("retained reader busy was not typed: %v", err)
	}
}
