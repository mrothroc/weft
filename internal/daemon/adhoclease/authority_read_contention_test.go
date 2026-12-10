package adhoclease_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAuthorityReadWALWriterDoesNotBlockRead(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	release := holdRenewalWriter(t, f)
	defer release()
	start := time.Now()
	if err := adhoclease.CheckAuthorityForTest(f.store, t.Context(), g, adhoclease.Active); err != nil {
		t.Fatalf("ordinary WAL writer blocked authority SELECT: %v", err)
	}
	_, err := f.store.Renew(t.Context(), g)
	var coded interface {
		error
		Code() int
	}
	if !errors.As(err, &coded) || coded.Code()&255 != 5 || !executor.IsRenewalTransient(err, g.Binding()) {
		t.Fatalf("held writer failed to distinguish renewal UPDATE from authority SELECT: %v", err)
	}
	t.Logf("held real WAL BEGIN IMMEDIATE: check SELECT succeeded and renewal UPDATE returned BUSY; elapsed=%s", time.Since(start))
}

func TestAuthorityReadExclusiveLockDeniesEffectWithoutLoss(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "fixture_write")
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	// Probe a snapshot in rollback mode without changing the live fixture database.
	path := filepath.Join(t.TempDir(), "snapshot.db")
	if _, err := f.db.ExecContext(t.Context(), "VACUUM INTO ?", path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	var mode string
	if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("rollback probe: mode=%s err=%v", mode, err)
	}
	// Cache the schema before taking the exclusive lock: the failure is in SELECT.
	if err := db.QueryRow("SELECT count(*) FROM adhoc_grants").Scan(new(int)); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	}()
	conn, err := writer.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := conn.ExecContext(t.Context(), "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
	}()
	restore := adhoclease.SwapWriterForTest(f.store, db)
	defer restore()
	calls := 0
	start := time.Now()
	err = f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { calls++; return nil })
	var coded interface {
		error
		Code() int
	}
	if !errors.As(err, &coded) || coded.Code()&255 != 5 {
		t.Fatalf("exclusive lock did not reach check SELECT as real BUSY: %v", err)
	}
	assertAuthorityTransient(t, err, g, coded, "store_busy")
	if calls != 0 {
		t.Fatal("busy authority SELECT admitted effect")
	}
	t.Logf("rollback snapshot BEGIN EXCLUSIVE: actual check SELECT returned %T primary=%d in %s; diagnostic busy_timeout=0, production writer timeout unchanged", coded, coded.Code()&255, time.Since(start))
}
