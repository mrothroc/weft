package escalation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// coldLazyStore returns a LazyStore over <tmp>/.weft/daemon.db where the .weft
// directory does NOT exist, plus the db path.
func coldLazyStore(t *testing.T) (*LazyStore, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), ".weft", "daemon.db")
	return NewLazyStore(dbPath), dbPath
}

// seedStoreFile creates the escalation database OUT OF BAND, standing in for
// the plugin-side writer (workerEscalationCreator in
// plugins/weft-local/pluginserver), which is the component that actually
// creates .weft/daemon.db on the first escalation. The host reader must never
// create it.
func seedStoreFile(t *testing.T, dbPath string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close seeded store: %v", err)
	}
}

// TestLazyStoreOpensOnFirstUse pins the deferral contract: construction does
// no I/O, the first use opens the writer-created .weft/daemon.db, and later
// uses reuse the same open store.
func TestLazyStoreOpensOnFirstUse(t *testing.T) {
	store, dbPath := coldLazyStore(t)

	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("NewLazyStore touched the disk: stat(%s) err=%v, want IsNotExist", dbPath, err)
	}
	if got := store.OpenCount(); got != 0 {
		t.Fatalf("OpenCount after construction=%d, want 0", got)
	}

	// The writer creates the database; only then can the reader open it.
	seedStoreFile(t, dbPath)

	pending, err := store.ListPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("first ListPendingEscalations: %v", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending escalations=%d, want 0", len(pending))
	}
	if got := store.OpenCount(); got != 1 {
		t.Fatalf("OpenCount after first use=%d, want 1", got)
	}

	if _, err := store.ListPendingEscalations(context.Background()); err != nil {
		t.Fatalf("second ListPendingEscalations: %v", err)
	}
	if got := store.OpenCount(); got != 1 {
		t.Fatalf("OpenCount after second use=%d, want 1 (store must be reused)", got)
	}
}

// TestLazyStoreNeverCreatesTheDatabase is the regression boundary for the
// behaviour change that make check caught: attaching a provider that CREATES
// the store materializes three untracked WAL artifacts (daemon.db, -wal, -shm)
// in every project the moment any tool is called, dirtying the operator's
// worktree and tripping the release_shipped git_state gate — in a project that
// may never escalate. The host is the READER of this store and must create
// nothing.
func TestLazyStoreNeverCreatesTheDatabase(t *testing.T) {
	store, dbPath := coldLazyStore(t)
	weftDir := filepath.Dir(dbPath)

	pending, err := store.ListPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("ListPendingEscalations on a cold store: %v, want nil error", err)
	}
	if len(pending) != 0 {
		t.Fatalf("pending escalations=%d, want 0", len(pending))
	}
	count, err := store.CountPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("CountPendingEscalations on a cold store: %v, want nil error", err)
	}
	if count != 0 {
		t.Fatalf("pending count=%d, want 0", count)
	}
	if got := store.OpenCount(); got != 0 {
		t.Fatalf("OpenCount on a cold store=%d, want 0 (nothing may be opened)", got)
	}

	for _, path := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
			t.Fatalf("reader created %s: stat err=%v, want IsNotExist", path, statErr)
		}
	}
	if _, statErr := os.Stat(weftDir); !os.IsNotExist(statErr) {
		t.Fatalf("reader created the .weft directory %s: stat err=%v, want IsNotExist", weftDir, statErr)
	}
}

// TestLazyStoreResolveOnColdStoreErrors pins that ResolveEscalation does NOT
// absorb the absent-store condition the way the two read paths do: resolving an
// escalation that cannot exist is a genuine failure.
func TestLazyStoreResolveOnColdStoreErrors(t *testing.T) {
	store, dbPath := coldLazyStore(t)

	if _, err := store.ResolveEscalation(context.Background(), "id", "answer", "tester"); err == nil {
		t.Fatal("ResolveEscalation on a cold store returned nil error; it must not be silently absorbed")
	}
	if got := store.OpenCount(); got != 0 {
		t.Fatalf("OpenCount=%d, want 0", got)
	}
	if _, statErr := os.Stat(dbPath); !os.IsNotExist(statErr) {
		t.Fatalf("ResolveEscalation created %s: stat err=%v", dbPath, statErr)
	}
}

// TestLazyStoreConcurrentFirstUseOpensExactlyOnce exercises the double-checked
// lock under -race: 32 goroutines released simultaneously from a barrier all
// hit a COLD store over an existing database; exactly one open must win and
// none may error.
func TestLazyStoreConcurrentFirstUseOpensExactlyOnce(t *testing.T) {
	store, dbPath := coldLazyStore(t)
	seedStoreFile(t, dbPath)

	const n = 32
	start := make(chan struct{})
	type result struct {
		i   int
		err error
	}
	results := make(chan result, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			<-start
			var err error
			switch i % 4 {
			case 0:
				_, err = store.ListPendingEscalations(context.Background())
			case 1:
				_, err = store.ListAllEscalationsLimited(context.Background(), 1)
			case 2:
				_, err = store.CountPendingEscalations(context.Background())
			case 3:
				var tx *ImportTx
				tx, err = store.BeginImportTx(context.Background())
				if err == nil {
					err = tx.Rollback()
				}
			}
			results <- result{i: i, err: err}
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)

	for r := range results {
		if r.err != nil {
			t.Errorf("goroutine %d: %v", r.i, r.err)
		}
	}
	if got := store.OpenCount(); got != 1 {
		t.Fatalf("OpenCount=%d after %d concurrent first uses, want 1", got, n)
	}
}

// TestLazyStoreRetriesAfterFailedOpen is the discriminating test for the mutex
// design. Under a sync.Once the second call CANNOT succeed: the Once would have
// been spent by the first, failed attempt. Latching only on success is what
// makes the retry work — a transient I/O or permission fault must not turn into
// a dead MCP session until restart.
//
// The first open is made to fail with a REAL error and no injected seam: the
// daemon.db path IS a directory, so os.Stat SUCCEEDS (the path exists, it is
// just not a file) and ensureStore proceeds to NewStore, whose pragma setup
// then fails. This is the established repo trick (see
// plugins/weft-local/pluginserver/daemoncontract/bridge_daemon_worker_escalate_sweep_test.go).
func TestLazyStoreRetriesAfterFailedOpen(t *testing.T) {
	store, dbPath := coldLazyStore(t)

	if err := os.MkdirAll(dbPath, 0o755); err != nil {
		t.Fatalf("create daemon.db directory: %v", err)
	}

	if _, err := store.ListPendingEscalations(context.Background()); err == nil {
		t.Fatal("first call over a directory-at-dbPath succeeded; the failure must be real, not weakened away")
	}
	if got := store.OpenCount(); got != 0 {
		t.Fatalf("OpenCount after failed open=%d, want 0 (a failed attempt must not latch)", got)
	}

	if err := os.RemoveAll(dbPath); err != nil {
		t.Fatalf("clear obstruction: %v", err)
	}
	// With the obstruction gone the store is absent again, so the writer must
	// create it before the reader can open it.
	seedStoreFile(t, dbPath)

	if _, err := store.ListPendingEscalations(context.Background()); err != nil {
		t.Fatalf("second call after clearing the obstruction: %v (a retrying mutex must recover; sync.Once could not)", err)
	}
	if got := store.OpenCount(); got != 1 {
		t.Fatalf("OpenCount after successful retry=%d, want 1", got)
	}
}

// TestLazyStoreCloseBeforeAndAfterOpen pins Close's nil-safety, its
// non-creation of the file, and idempotency. Close is terminal, so the
// cold-Close and after-open halves use separate stores (a store closed before
// it was ever opened can never be opened afterwards — see
// TestLazyStoreClosedRefusesFurtherUse).
func TestLazyStoreCloseBeforeAndAfterOpen(t *testing.T) {
	cold, coldPath := coldLazyStore(t)

	if err := cold.Close(); err != nil {
		t.Fatalf("Close before open: %v, want nil", err)
	}
	if _, err := os.Stat(coldPath); !os.IsNotExist(err) {
		t.Fatalf("Close before open created %s: stat err=%v", coldPath, err)
	}

	store, dbPath := coldLazyStore(t)
	seedStoreFile(t, dbPath)
	if _, err := store.ListPendingEscalations(context.Background()); err != nil {
		t.Fatalf("open via first use: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close after open: %v, want nil", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("second Close: %v, want nil (Close must be idempotent)", err)
	}
}

// TestLazyStoreClosedRefusesFurtherUse pins the TERMINAL contract: after Close,
// no method may silently reopen the database (which would recreate the file and
// leak a connection pool that shutdown already ran past).
func TestLazyStoreClosedRefusesFurtherUse(t *testing.T) {
	store, dbPath := coldLazyStore(t)
	seedStoreFile(t, dbPath)
	if _, err := store.ListPendingEscalations(context.Background()); err != nil {
		t.Fatalf("open via first use: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	assertClosed := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, ErrStoreClosed) {
			t.Fatalf("%s after Close: err=%v, want ErrStoreClosed", name, err)
		}
	}
	_, err := store.ListPendingEscalations(context.Background())
	assertClosed("ListPendingEscalations", err)
	_, err = store.ResolveEscalation(context.Background(), "id", "answer", "tester")
	assertClosed("ResolveEscalation", err)
	_, err = store.CountPendingEscalations(context.Background())
	assertClosed("CountPendingEscalations", err)
	if got := store.OpenCount(); got != 1 {
		t.Fatalf("OpenCount after use-after-Close=%d, want 1 (no reopen may happen)", got)
	}
	if _, statErr := os.Stat(dbPath); statErr != nil {
		t.Fatalf("db file vanished: %v", statErr)
	}

	// Never-opened store: Close then a call must refuse and must NOT create the
	// database file.
	cold, coldPath := coldLazyStore(t)
	if err := cold.Close(); err != nil {
		t.Fatalf("Close on cold store: %v, want nil", err)
	}
	_, err = cold.ListPendingEscalations(context.Background())
	assertClosed("cold ListPendingEscalations", err)
	if _, statErr := os.Stat(coldPath); !os.IsNotExist(statErr) {
		t.Fatalf("call after cold Close created %s: stat err=%v", coldPath, statErr)
	}
	if got := cold.OpenCount(); got != 0 {
		t.Fatalf("OpenCount on cold closed store=%d, want 0", got)
	}
}
