package sqlite

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestIssuerInspectionProductionWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sdlc.db")
	store, err := New(path, "", false)
	if err != nil {
		t.Fatal(err)
	}
	var mode string
	if err = store.DB().QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("production mode=%s: %v", mode, err)
	}
	// The production initializer's native identity is still visible through WAL.
	want, err := AdhocStoreID(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	view, err := NewInspection(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := AdhocStoreID(t.Context(), view)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatal("live inspection ignored WAL identity")
	}
	if _, err = view.DB().Exec(`UPDATE _weft_meta SET value='forbidden' WHERE key='adhoc_store_id'`); err == nil {
		t.Fatal("inspection allowed logical mutation")
	}
	if err = view.Close(); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	view, err = NewInspection(path)
	if err != nil {
		t.Fatal("closed production WAL journal refused:", err)
	}
	got, err = AdhocStoreID(t.Context(), view)
	if err != nil || got != want {
		t.Fatalf("closed inspection: %v", err)
	}
	if err = view.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("inspection changed main database")
	}
}

func TestIssuerInspectionConcurrentNativeWriter(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "sdlc.db"), "", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	view, err := NewInspection(store.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := view.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	// Establish an actual read snapshot before starting the writer, and keep
	// it alive until every write acknowledges. Scheduler ordering cannot turn
	// this into a writer that finishes before the inspection read begins.
	err = view.WithReadTx(ctx, func(tx storage.Store) error {
		if _, err := AdhocStoreID(ctx, tx); err != nil {
			return err
		}
		go func() {
			for i := 0; i < 12; i++ {
				if _, err := store.DB().ExecContext(ctx, `INSERT INTO _weft_meta(key,value) VALUES('inspection-writer',1) ON CONFLICT(key) DO UPDATE SET value=CAST(value AS INTEGER)+1`); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if _, err := AdhocStoreID(ctx, view); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err = store.DB().QueryRow(`SELECT value FROM _weft_meta WHERE key='inspection-writer'`).Scan(&count); err != nil || count != 12 {
		t.Fatalf("acknowledged writer changes lost: %d %v", count, err)
	}
}
