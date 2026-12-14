package storeinit

import (
	"context"
	"errors"
	"os"
	"sync"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// ErrClosed is returned by every resolution after terminal closure.
var ErrClosed = errors.New("lazy store is closed")

// LazyHandle serializes initialization and owns terminal closure. A SUCCESSFUL
// store is held for the handle's lifetime, but a FAILED open is latched ONLY when
// genuinely fatal (see isFatalOpenError). A transient failure (SQLITE_BUSY
// "database is locked", an I/O or permission error) latches NOTHING, so the next
// call re-attempts the open instead of turning a momentary fault into a dead
// process. Ordinary cohabitation failures follow the same retry rule.
//
// The gate lets a waiting request cancel while serializing the open and success
// callback. Concurrent callers can only see the fully initialized store.
//
// Store operations after resolution run outside the gate and may race with Close.
type LazyHandle struct {
	gate      chan struct{}
	open      func(context.Context) (storage.Store, error)
	onSuccess func(storage.Store)
	store     storage.Store
	fatal     error
	closed    bool
}

// NewLazyHandle does not open storage. The callback completes before publication,
// runs once on success, and must not re-enter this handle (including through listeners).
func NewLazyHandle(open func() (storage.Store, error), onSuccess func(storage.Store)) *LazyHandle {
	return NewLazyHandleContext(func(context.Context) (storage.Store, error) { return open() }, onSuccess)
}

// NewLazyHandleContext supplies the request to the first opener only.
func NewLazyHandleContext(open func(context.Context) (storage.Store, error), onSuccess func(storage.Store)) *LazyHandle {
	return &LazyHandle{gate: make(chan struct{}, 1), open: open, onSuccess: onSuccess}
}

// Resolve makes one attempt. Waiting callers may retry after an ordinary failure;
// successful stores and typed incompatibility errors remain cached until Close.
func (l *LazyHandle) Resolve() (storage.Store, error) {
	return l.ResolveContext(context.Background())
}

// ResolveContext uses the same publication, retry and close owner as Resolve.
func (l *LazyHandle) ResolveContext(ctx context.Context) (storage.Store, error) {
	if err := l.acquire(ctx); err != nil {
		return nil, err
	}
	defer l.release()
	return l.resolveLockedContext(ctx)
}

func (l *LazyHandle) resolveLockedContext(ctx context.Context) (storage.Store, error) {
	// Close is TERMINAL and checked first, so a closed handle never opens
	// (or re-opens), even after a failure that would otherwise be retryable.
	if l.closed {
		return nil, ErrClosed
	}
	if l.store != nil {
		return l.store, nil
	}
	if l.fatal != nil {
		return nil, l.fatal
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := l.open(ctx)
	if err != nil {
		if isFatalOpenError(err) {
			l.fatal = err
		}
		return nil, err
	}
	if l.onSuccess != nil {
		l.onSuccess(s)
	}
	l.store = s
	return s, nil
}

// isFatalOpenError reports whether an open failure is an incompatible-schema
// error that retry cannot cure: IncompatibleDatabaseError for a foreign lineage,
// or SchemaVersionMismatchError for a database stamped newer than this binary.
// These are the same two classes mapError surfaces as INCOMPATIBLE_DATABASE;
// wrapping must not lose their classification. Re-opening alone cannot make
// an incompatible database compatible, so these errors remain latched.
func isFatalOpenError(err error) bool {
	var incompatible *sqlite.IncompatibleDatabaseError
	var mismatch *sqlite.SchemaVersionMismatchError
	return errors.As(err, &incompatible) || errors.As(err, &mismatch)
}

// WithUnopened admits offline maintenance before this handle has been opened,
// and prevents a normal first open until that work releases the handle.
func (l *LazyHandle) WithUnopened(fn func()) error {
	_ = l.acquire(context.Background())
	defer l.release()
	if l.closed {
		return ErrClosed
	}
	if l.store != nil || l.fatal != nil {
		return errors.New("project store has already been opened")
	}
	fn()
	return nil
}

// Close is safe concurrently with Resolve: both hold the same gate, and Resolve
// holds it across the open and success callback. Close arriving during an open
// waits for it, then closes the store it produced. If no store was opened (or
// opening failed), there is nothing to close, but shutdown is still terminal.
// Every later Resolve returns ErrClosed without opening. A published store is
// closed once, and closure remains terminal even when the underlying Close fails.
func (l *LazyHandle) Close() error {
	_ = l.acquire(context.Background())
	defer l.release()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.store != nil {
		return l.store.Close()
	}
	return nil
}

// Read snapshots belong to a request, not the process. Each handle resolves only
// on first use so parameter and workspace validation retain their normal order.
type readSnapshotKey struct{}
type readSnapshot struct {
	mu    sync.Mutex
	views map[*LazyHandle]readView
}
type readView struct {
	store storage.Store
	err   error
}

func WithReadSnapshot(ctx context.Context) context.Context {
	return context.WithValue(ctx, readSnapshotKey{}, &readSnapshot{views: make(map[*LazyHandle]readView)})
}

// AbsentReadPolicy carries a trusted project root and an optional host refusal.
type AbsentReadPolicy struct {
	ProjectRoot    string
	RefusalMessage string
}

// AbsentReadRefusal is request-local and never latched as an opener failure.
type AbsentReadRefusal struct{ Message string }

func (e *AbsentReadRefusal) Error() string { return e.Message }

type writeAccessKey struct{}
type mutationKey struct{}

// WithWriteAccess lets preparatory reads use the normal opener within a mutation.
func WithWriteAccess(ctx context.Context) context.Context {
	return context.WithValue(ctx, writeAccessKey{}, true)
}

// WithStoreMutation marks an admitted mutation and its preparatory reads.
func WithStoreMutation(ctx context.Context) context.Context {
	return context.WithValue(WithWriteAccess(ctx), mutationKey{}, true)
}

// IsEmptyReadStore distinguishes the request-local view from a real store.
func IsEmptyReadStore(s storage.Store) bool {
	_, empty := s.(*emptyReadStore)
	return empty
}

// ResolveRead re-observes absence for each governed request. Empty and refused
// views remain request-local; only a real successful open publishes a handle.
func (l *LazyHandle) ResolveRead(ctx context.Context, path string, policy AbsentReadPolicy) (storage.Store, error) {
	if err := l.acquire(ctx); err != nil {
		return nil, err
	}
	defer l.release()
	if l.closed {
		return nil, ErrClosed
	}
	if l.fatal != nil {
		return nil, l.fatal
	}
	writeAccess, _ := ctx.Value(writeAccessKey{}).(bool)
	if writeAccess || ctx.Err() != nil {
		return l.resolveLockedContext(ctx)
	}
	snapshot, _ := ctx.Value(readSnapshotKey{}).(*readSnapshot)
	if snapshot != nil {
		snapshot.mu.Lock()
		view, ok := snapshot.views[l]
		snapshot.mu.Unlock()
		if ok {
			return view.store, view.err
		}
	}
	view, cache := l.observeRead(ctx, path, policy)

	if snapshot != nil && cache {
		snapshot.mu.Lock()
		snapshot.views[l] = view
		snapshot.mu.Unlock()
	}
	return view.store, view.err
}

type projectReadAdmissionKey struct{}

type projectReadAdmission struct {
	guard       *storepaths.ProjectStoreGuard
	transferred bool
}

func (l *LazyHandle) observeRead(ctx context.Context, path string, policy AbsentReadPolicy) (readView, bool) {
	if l.store != nil {
		store, err := l.resolveLockedContext(ctx)
		return readView{store: store, err: err}, true
	}
	if path == "" {
		return readView{err: errors.New("no project store path selected")}, false
	}
	dir, dirErr := storepaths.ProjectFamilyDir(path)
	if dirErr != nil && !errors.Is(dirErr, os.ErrNotExist) {
		return readView{err: dirErr}, false
	}
	guard, err := storepaths.ProbeProjectStoreContext(ctx, dir, false)
	if err != nil {
		return readView{err: err}, false
	}
	admission := &projectReadAdmission{guard: guard}
	defer func() {
		if !admission.transferred {
			_ = guard.Close()
		}
	}()
	selected, err := storepaths.EvaluateRead(path, policy.ProjectRoot, os.Stat)
	var refusal *storepaths.ExpectedStoreRefusal
	if err != nil && !errors.As(err, &refusal) {
		return readView{err: err}, false
	}
	missingState := errors.Is(dirErr, os.ErrNotExist) || dir != "" && guard == nil
	if missingState && !selected.Absent {
		// The state directory appeared after the probe. A later request can
		// open the store once it acquires admission for that directory.
		return readView{err: &os.PathError{Op: "admitting read of newly created store", Path: selected.Path, Err: storepaths.ErrProjectStoreBusy}}, false
	}
	if legacyErr := checkLegacyStore(ctx, path, guard); legacyErr != nil {
		return readView{err: legacyErr}, false
	}
	if selected.Absent {
		return absentStoreView(policy, refusal), !missingState
	}
	ctx = context.WithValue(ctx, projectReadAdmissionKey{}, admission)
	store, err := l.resolveLockedContext(context.WithValue(ctx, existingStoreReadKey{}, true))
	if errors.As(err, &refusal) || errors.Is(err, ErrCanonicalStoreAbsent) {
		return absentStoreView(policy, refusal), true
	}
	return readView{store: store, err: err}, true
}

func absentStoreView(policy AbsentReadPolicy, refusal *storepaths.ExpectedStoreRefusal) readView {
	if policy.RefusalMessage != "" {
		return readView{err: &AbsentReadRefusal{Message: policy.RefusalMessage}}
	}
	if refusal != nil {
		return readView{err: &AbsentReadRefusal{Message: refusal.Error()}}
	}
	return readView{store: &emptyReadStore{}}
}

func (l *LazyHandle) acquire(ctx context.Context) error {
	// An idle gate lets a caller inspect already-published state even when
	// its context is canceled. A cold resolve checks again before opening.
	select {
	case l.gate <- struct{}{}:
		return nil
	default:
	}
	select {
	case l.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return escalation.InboxAcquisitionError(ctx, "sdlc.db", ctx.Err(), true)
	}
}

func (l *LazyHandle) release() { <-l.gate }
