package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// holdJournalWriteLock takes the journal's write lock on its own connection
// until release is called, so every other writer waits out its busy timeout.
func holdJournalWriteLock(t *testing.T, path string) (release func()) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	return func() {
		_, _ = conn.ExecContext(context.Background(), "ROLLBACK")
		_ = conn.Close()
		_ = db.Close()
	}
}

// Contention on the admission journal is the store's bounded wait followed by
// its typed, retryable busy refusal on every admission path, never the raw
// driver error, and the same key admits once the lock is released.
func TestAdmissionJournalContentionIsTypedBusy(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		name := map[bool]string{false: "enqueue", true: "redispatch"}[redispatch]
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			s, _ := newContendedServiceWithJournal(t, path)
			// A first admission creates the journal and its schema.
			p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "warm", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatalf("warm-up admission: %v", err)
			}
			p.FinalizeSession(context.Background())
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("journal not created: %v", err)
			}
			release := holdJournalWriteLock(t, path)
			submit, finalize, err := prepare(t, s, redispatch)
			if err == nil {
				err = submit(context.Background())
				finalize(context.Background())
			}
			release()
			if !errors.Is(err, admissionstore.ErrEffectBusy) {
				t.Fatalf("contended %s admission returned %v, want the typed admissionstore.ErrEffectBusy", name, err)
			}
			// The documented remedy: retry the same admission key.
			submit, finalize, err = prepare(t, s, redispatch)
			if err != nil {
				t.Fatalf("same-key retry after contention: %v", err)
			}
			defer finalize(context.Background())
			if err := submit(context.Background()); err != nil {
				t.Fatalf("same-key retry submit: %v", err)
			}
		})
	}
}

// A store failure that is not contention keeps its own meaning.
func TestAdmissionJournalNonContentionIsNotBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s, _ := newServiceWithJournal(t, path)
	p, err := s.PrepareEnqueue(context.Background(), dispatch.EnqueueInput{TaskID: "warm", Target: "cloud", Executor: "engine"}, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatalf("warm-up admission: %v", err)
	}
	p.FinalizeSession(context.Background())
	// Replace the journal with bytes that are not a database.
	if err := os.WriteFile(path, []byte("not a sqlite database, written by the test"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(path + suffix)
	}
	_, _, err = prepare(t, s, false)
	if err == nil {
		t.Fatal("admission against a corrupt journal succeeded")
	}
	if errors.Is(err, admissionstore.ErrEffectBusy) {
		t.Fatalf("a corrupt journal was reported as retryable contention: %v", err)
	}
}
