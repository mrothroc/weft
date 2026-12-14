package escalation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// ErrStoreClosed is returned by every LazyStore method once Close has run.
// Close is TERMINAL: a closed store cannot be reopened, so a late call fails
// loudly instead of silently reopening the database and leaking a connection
// pool.
var ErrStoreClosed = errors.New("escalation store is closed")

// errStoreAbsent reports that the escalation database does not exist yet. The
// host is the READER of this store; the plugin-side worker is its WRITER. The
// reader must never bring the database into existence, so absence is reported
// (and, for the read paths, treated as an accurate empty answer) rather than
// papered over by creating the file.
var errStoreAbsent = errors.New("escalation store does not exist yet")

// LazyStore defers opening the daemon escalation database (.weft/daemon.db)
// until the first method call. Reads and resolution never create it; only an
// explicit BeginImportTx may create storage. It is a process-lifetime
// wrapper around *Store and is safe for concurrent use.
//
// Why this exists: the MCP daemon tool used to attach its escalation provider
// only when <projectRoot>/.weft/daemon.db already existed at MCP START (an
// os.Stat gate in internal/app/app_executors.go). But the plugin-side writer
// (workerEscalationCreator in plugins/weft-local/pluginserver) CREATES that
// database lazily on the FIRST escalation, so a session that booted before any
// escalation had no provider at all and refused `daemon action=redispatch`
// with "escalation provider not configured" — even after the store came into
// existence in that same session.
//
// The fix is to re-ask existence at USE time, not to create the store from the
// reader side. Attaching a provider that creates the file would materialize
// three untracked WAL artifacts (daemon.db, -wal, -shm) in every project the
// moment any tool is called — dirtying the operator's worktree and tripping the
// release_shipped git_state gate — in projects that may never escalate.
//
// ensureStore mirrors the plugin-side workerEscalationCreator.ensureStore in
// one respect deliberately: a plain mutex that latches the open store ONLY ON
// SUCCESS. ⛔ Not sync.Once: Once records the ATTEMPT, not the outcome. A first
// open failing on a transient I/O or permission error would spend the Once and
// leave every later call with an unusable provider and no retry — a transient
// fault turned into a dead MCP session until restart. Latching only on success
// retries naturally on the next call.
type LazyStore struct {
	dbPath string
	mu     sync.Mutex
	store  *Store
	opens  int  // successful opens; guarded by mu
	closed bool // terminal Close; guarded by mu
}

// NewLazyStore returns a provider whose reads open dbPath only after a writer
// creates it. BeginImportTx may explicitly create it. Construction performs no
// I/O and never touches the disk.
func NewLazyStore(dbPath string) *LazyStore {
	return &LazyStore{dbPath: dbPath}
}

// ensureStore returns the cached store, opening it on first successful use.
// It never creates the database: if the file does not exist it returns
// errStoreAbsent and latches nothing, so a later call after the worker creates
// the file opens normally. Once Close has run the store is terminal and every
// call fails with ErrStoreClosed.
func (l *LazyStore) ensureStore(ctx context.Context) (*Store, error) {
	return l.ensureStoreWithCreate(ctx, false)
}

// ensureStoreWithCreate shares the successful-open latch across readers and
// explicit import writers. Only an import may create a missing database.
func (l *LazyStore) ensureStoreWithCreate(ctx context.Context, create bool) (*Store, error) {
	if err := AcquireInboxLock(ctx, &l.mu); err != nil {
		return nil, err
	}
	defer l.mu.Unlock()
	if l.closed {
		return nil, ErrStoreClosed
	}
	if l.store != nil {
		return l.store, nil
	}
	// This os.Stat is asked PER CALL — it is not the defect being fixed. The
	// defect was a stat evaluated ONCE at MCP boot, whose answer could never
	// change for the life of the session, so a session that booted before the
	// worker created daemon.db refused redispatch forever. This one is re-asked
	// on every use and therefore observes the worker's later creation. Do not
	// "simplify" it back into a boot-time gate.
	var store *Store
	var err error
	if create {
		if err = os.MkdirAll(filepath.Dir(l.dbPath), 0o755); err != nil {
			return nil, fmt.Errorf("create escalation store directory: %w", err)
		}
		store, err = OpenInbox(ctx, l.dbPath, true)
	} else {
		if _, err := os.Stat(l.dbPath); err != nil {
			if os.IsNotExist(err) {
				return nil, errStoreAbsent
			}
			return nil, fmt.Errorf("stat escalation store: %w", err)
		}
		store, err = OpenInbox(ctx, l.dbPath, false)
	}
	if err != nil {
		return nil, fmt.Errorf("open escalation store: %w", err)
	}
	l.store = store
	l.opens++
	return store, nil
}

// ListPendingEscalations returns every unresolved escalation. An absent store
// yields (nil, nil): no database means no escalations, which is an accurate
// answer, not a swallowed error. The host reader must not create the file to
// manufacture one.
func (l *LazyStore) ListPendingEscalations(ctx context.Context) ([]*Escalation, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	store, err := l.ensureStore(ctx)
	if err != nil {
		if errors.Is(err, errStoreAbsent) {
			return nil, nil
		}
		return nil, err
	}
	return store.ListPendingEscalations(ctx)
}

// ResolveEscalation records a human answer. Absence means no such escalation,
// not permission to create storage.
func (l *LazyStore) ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*Escalation, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	store, err := l.ensureStore(ctx)
	if err != nil {
		if errors.Is(err, errStoreAbsent) {
			err = ErrNotFound
		}
		return nil, fmt.Errorf("resolve escalation: %w", err)
	}
	return store.ResolveEscalation(ctx, id, answer, resolvedBy)
}

// CountPendingEscalations returns the number of unresolved escalations. An
// absent store yields (0, nil) for the same reason as ListPendingEscalations.
// This method is REQUIRED: the MCP response decorator type-asserts the
// escalation provider to an interface carrying CountPendingEscalations
// (internal/mcp/response_decorator.go:267-276), and *Store satisfies it
// (asserted at response_decorator.go:293). Without it the pending-escalation
// hint would silently disappear from MCP responses.
func (l *LazyStore) CountPendingEscalations(ctx context.Context) (int, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	store, err := l.ensureStore(ctx)
	if err != nil {
		if errors.Is(err, errStoreAbsent) {
			return 0, nil
		}
		return 0, err
	}
	return store.CountPendingEscalations(ctx)
}

// Close closes the cached store if one was opened and clears the cache. It is
// TERMINAL: l.closed is latched, so a later method call returns ErrStoreClosed
// rather than silently reopening the database. That guard exists for a
// shutdown path: a plugin closes the provider it owns, and no later call may
// reopen a pool that shutdown already ran past. Close is safe on a never-opened LazyStore (returns nil, creates
// no file) and idempotent (a second Close returns nil).
func (l *LazyStore) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.store == nil {
		return nil
	}
	err := l.store.Close()
	l.store = nil
	return err
}

// OpenCount returns the number of successful opens. A failed attempt does not
// increment it — the discriminator between a retrying mutex and a spent
// sync.Once.
func (l *LazyStore) OpenCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.opens
}

var _ EscalationProvider = (*LazyStore)(nil)
var _ PendingCountProvider = (*LazyStore)(nil)
var _ io.Closer = (*LazyStore)(nil)
