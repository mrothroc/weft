package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	_ "modernc.org/sqlite"
)

// querier is the common interface between *sql.DB and *sql.Tx,
// allowing shared query functions to work with both.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// formatTime renders a time as the canonical fixed-width UTC timestamp string
// used for every write in this store. It delegates to core/timefmt.Format — the
// single source of the on-disk layout, shared with the host quest/escalation
// stores and the migration runner so no copy of the layout string can drift.
// Unlike time.RFC3339Nano (which trims trailing fractional zeros, yielding
// variable-width strings that lexically mis-sort), it always emits nine
// fractional digits, so byte order matches chronological order under a lexical
// ORDER BY. Use it (never time.RFC3339Nano) for any value that lands in a
// timestamp column or a timestamp comparison argument.
func formatTime(t time.Time) string {
	return timefmt.Format(t)
}

// parseNullTime parses a sql.NullString into a *time.Time. Returns nil if the
// NullString is not valid. timefmt.Parse deliberately accepts BOTH the canonical
// fixed-width form and legacy variable-precision spellings, so pre-migration
// databases and interchange import envelopes still read correctly.
func parseNullTime(ns sql.NullString, fieldName string) (*time.Time, error) {
	if !ns.Valid {
		return nil, nil
	}
	t, err := timefmt.Parse(ns.String)
	if err != nil {
		return nil, fmt.Errorf("parsing %s %q: %w", fieldName, ns.String, err)
	}
	return &t, nil
}

// formatNullableTime converts a *time.Time to a database-safe value: nil (SQL
// NULL) when the pointer is nil, otherwise the canonical fixed-width UTC
// timestamp string (see formatTime / core/timefmt).
func formatNullableTime(t *time.Time) any {
	return timefmt.FormatNullable(t)
}

// SQLiteStore implements storage.Store backed by a SQLite database.
type SQLiteStore struct {
	projectGuard  *storepaths.ProjectStoreGuard
	guardClose    sync.Once
	guardErr      error
	maintenance   bool
	db            *sql.DB
	dbPath        string                 // on-disk path, retained so errors can name the file
	projectRoot   string                 // root directory for export file paths
	workflowRoot  atomic.Pointer[string] // active workflow root, independent of exports
	exportEnabled bool                   // whether to write JSON exports on mutation
	exportMu      sync.Mutex             // serializes export file writes for ordering guarantee
}

// WorkflowProjectRoot is the root used by service workflow resolution.
func (s *SQLiteStore) WorkflowProjectRoot() string {
	if root := s.workflowRoot.Load(); root != nil {
		return *root
	}
	return s.projectRoot
}

// SetWorkflowProjectRoot binds an injected store to the plugin's operator root.
// It leaves export paths intact and is called before publishing plugin services.
func (s *SQLiteStore) SetWorkflowProjectRoot(root string) { s.workflowRoot.Store(&root) }

// Compile-time check that SQLiteStore implements storage.Store.
var _ storage.Store = (*SQLiteStore)(nil)

// New creates a new SQLiteStore, opening the database at dbPath.
// projectRoot is the project root directory used for export file paths.
// exportEnabled controls whether JSON files are written on mutations.
//
// It creates parent directories if needed, sets pragmas (WAL, foreign keys,
// busy timeout), verifies them, and initializes the schema.
func New(dbPath, projectRoot string, exportEnabled bool, options ...OpenOption) (*SQLiteStore, error) {
	return NewWithContext(context.Background(), dbPath, projectRoot, exportEnabled, options...)
}

// NewWithContext uses the same opener as New. The request supplies progress
// and cancellation for backup, and the scoped timer source for WAL setup.
func NewWithContext(request context.Context, dbPath, projectRoot string, exportEnabled bool, options ...OpenOption) (store *SQLiteStore, err error) {
	walTimeout := context.WithTimeout
	var opts openOptions
	for _, option := range options {
		option(&opts)
	}
	const normalBusyTimeout = 5000 // milliseconds
	normalBusyPragma := fmt.Sprintf("PRAGMA busy_timeout=%d", normalBusyTimeout)
	operationCtx := context.Background()
	_, inbox := escalation.InboxBudgetCutoff(request)
	inbox = inbox && !opts.maintenance
	if inbox {
		var cancel context.CancelFunc
		request, cancel = escalation.WithInboxBudget(request)
		defer cancel()
	}
	if (opts.existingOnly || inbox) && !opts.maintenance {
		operationCtx = openDeadlineContext{request}
	}
	deadline, bounded := operationCtx.Deadline()
	// A native busy wait can finish after the deadline but before the
	// request timer runs. Use the same cutoff for errors and publication.
	openErr := func() error {
		if err := operationCtx.Err(); err != nil {
			return err
		}
		if bounded && !time.Now().Before(deadline) {
			return context.DeadlineExceeded
		}
		return nil
	}
	guard, err := admitSQLiteProjectOpen(operationCtx, dbPath, !opts.maintenance && !opts.existingOnly, opts.project)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store != nil || opts.project.held == nil {
			finishSQLiteProjectOpen(guard, store)
		}
	}()
	if opts.maintenance {
		if _, err := os.Stat(dbPath); err != nil {
			return nil, err
		}
	}
	locator := dbPath
	if opts.maintenance || opts.existingOnly {
		absolute, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, err
		}
		locator = sqliteuri.File(absolute, "mode=rw")
	} else if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("creating database directory: %w", err)
	}
	// Connection-local pragmas are applied by the connector on every new
	// connection, never once with db.Exec: database/sql replaces a connection
	// the driver reports bad (and the WAL switch discards its own), and a
	// replacement would otherwise run with no busy handler and no foreign-key
	// enforcement for the rest of the process. Set busy_timeout first so
	// subsequent statements can wait for a held lock. Decision-migration
	// maintenance only needs the busy handler.
	connectionPragmas := []string{normalBusyPragma, "PRAGMA foreign_keys=ON"}
	if opts.maintenance {
		connectionPragmas = []string{normalBusyPragma}
	}
	db, boundary, err := sqliteguard.Open(locator, "decision_migration_control", connectionPragmas)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}

	defer func() {
		if store == nil {
			_ = db.Close() // Initialization failed before publication.
			if inbox {
				err = escalation.InboxAcquisitionError(request, inboxSDLC, err, false)
			} else if expired := openErr(); expired != nil {
				err = expired
			}
		}
	}()
	db.SetMaxOpenConns(1)
	busy := normalBusyTimeout
	// SQLite may finish its native busy wait after context cancellation.
	// Refresh the budget before each initialization phase, rounding up to
	// milliseconds so SQLite does not give up just before the deadline.
	setInitBusyTimeout := func() error {
		if !bounded {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return context.DeadlineExceeded
		}
		wait := min(remaining, normalBusyTimeout*time.Millisecond)
		busy = int((wait + time.Millisecond - 1) / time.Millisecond)
		if inbox {
			busy = 0
		}
		_, err := db.ExecContext(operationCtx, fmt.Sprintf("PRAGMA busy_timeout=%d", busy))
		return err
	}
	if err := setInitBusyTimeout(); err != nil {
		return nil, err
	}
	if err := checkDecisionMigrationOpenOn(operationCtx, db); err != nil && !opts.maintenance {
		return nil, err
	}

	if opts.maintenance {
		s := &SQLiteStore{db: db, dbPath: dbPath, projectRoot: projectRoot, maintenance: true}
		if err := s.verifyDecisionMaintenanceOpen(); err != nil {
			return nil, err
		}
		boundary.Enable()
		return s, nil
	}

	s := &SQLiteStore{
		db:            db,
		dbPath:        dbPath,
		projectRoot:   projectRoot,
		exportEnabled: exportEnabled,
	}

	boundary.BeginInitialization()
	if bounded {
		// Bound the initializing BEGIN IMMEDIATE retry so a native busy wait
		// that a Go preemption signal cuts short cannot surface SQLITE_BUSY
		// before the caller's deadline. Cleared once initialization ends.
		boundary.SetInitializationDeadline(deadline)
		defer boundary.ClearInitializationDeadline()
	}
	if err := setInitBusyTimeout(); err != nil {
		return nil, err
	}
	migration := schemaMigrationOpen{context: request, operationContext: operationCtx}
	upgraded, err := s.upgradeBeforeWAL(migration)
	if err != nil {
		return nil, fmt.Errorf("initializing schema: %w", err)
	}
	// Set pragmas for performance and correctness, and verify each took effect.
	// The WAL switch retries contention under its own budget, capped by
	// the request's deadline on existing-file opens.
	if err := setInitBusyTimeout(); err != nil {
		return nil, err
	}
	pragmas := []struct {
		set    string
		verify string
		expect string
	}{
		{"", "PRAGMA busy_timeout", fmt.Sprint(busy)},
		{"PRAGMA journal_mode=WAL", "PRAGMA journal_mode", "wal"},
		{"", "PRAGMA foreign_keys", "1"}, // Set on every connection by the connector.
	}

	for _, p := range pragmas {
		if p.set != "" {
			var setErr error
			if p.set == "PRAGMA journal_mode=WAL" {
				var mode string
				setErr = db.QueryRowContext(operationCtx, "PRAGMA journal_mode").Scan(&mode)
				if setErr == nil && mode != "wal" {
					walCtx, cancelWAL := walOpenContext(operationCtx, request, walTimeout)
					setErr = sqliteguard.WithSourceWAL(walCtx, db, func(ctx context.Context, c *sql.Conn) error {
						return sqliteguard.CheckSourceLegacyOn(ctx, c, "decision_migration_control", true)
					})
					cancelWAL()
					if setErr == nil {
						// WAL switching may replace the native connection.
						setErr = setInitBusyTimeout()
					}
				}
			} else {
				_, setErr = db.ExecContext(operationCtx, p.set)
			}
			if err := setErr; err != nil {
				return nil, fmt.Errorf("setting pragma %q: %w", p.set, err)
			}
		}

		var got string
		if err := db.QueryRowContext(operationCtx, p.verify).Scan(&got); err != nil {
			return nil, fmt.Errorf("verifying pragma %q: %w", p.verify, err)
		}
		if got != p.expect {
			return nil, fmt.Errorf("pragma %q: expected %q, got %q", p.verify, p.expect, got)
		}
	}

	if err := setInitBusyTimeout(); err != nil {
		return nil, err
	}
	if err := s.initSchema(migration, upgraded); err != nil {
		return nil, fmt.Errorf("initializing schema: %w", err)
	}

	boundary.Enable()
	if opts.initialize != nil {
		if err := setInitBusyTimeout(); err != nil {
			return nil, err
		}
		if err := opts.initialize(operationCtx, db); err != nil {
			return nil, err
		}
	}
	if bounded {
		if _, err := db.ExecContext(operationCtx, normalBusyPragma); err != nil {
			return nil, err
		}
	}
	if err := openErr(); err != nil {
		return nil, err
	}
	return s, nil
}

// openDeadlineContext carries cancellation into initialization without
// inheriting the caller's SQLite or lease authority.
type openDeadlineContext struct{ context.Context }

func (openDeadlineContext) Value(any) any { return nil }

type walDeadline struct {
	context.Context
	cutoff time.Time
}

func (c walDeadline) Deadline() (time.Time, bool) { return c.cutoff, true }

func walOpenContext(operation, request context.Context, factory func(context.Context, time.Duration) (context.Context, context.CancelFunc)) (context.Context, context.CancelFunc) {
	const budget = 5 * time.Second
	base := execproc.OwnedTimeoutSourceContext(openDeadlineContext{operation}, request, "sqlite-wal-open", "sqlite-wal-retry")
	source := execproc.TimeoutSourceFromContext(base, "sqlite-wal-open")
	if source == nil {
		return factory(base, budget)
	}
	cutoff := time.Now().Add(budget)
	if deadline, ok := base.Deadline(); ok && deadline.Before(cutoff) {
		cutoff = deadline
	}
	ctx, cancel := execproc.TimeoutContext(base, budget, source)
	return walDeadline{Context: ctx, cutoff: cutoff}, cancel
}

// Close closes the underlying database connection. Nil and uninitialized stores
// are safe to clean up after a constructor error.
func (s *SQLiteStore) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.guardClose.Do(func() { s.guardErr = s.projectGuard.Close() })
	return errors.Join(err, s.guardErr)
}

// DB exposes the underlying SQLite handle for focused integrations such as
// the local daemon queue.
func (s *SQLiteStore) DB() *sql.DB {
	return s.db
}

// maybeExport writes a JSON export file for the given entity if export is enabled.
// Export failures are logged to stderr but never returned as errors.
func (s *SQLiteStore) maybeExport(entityType, id string, v any) {
	if !s.exportEnabled {
		return
	}
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	if err := withCapturedExportEffect(s.db, s.dbPath, func(ctx context.Context, conn *sql.Conn) error {
		return publishMirror(ctx, conn, s.projectRoot, entityType, id, v)
	}); err != nil {
		slog.Warn("export failed", "entity", entityType, "id", id, "error", err)
	}
}

// maybeRemoveExport removes the JSON export file for the given entity if export is enabled.
// Removal failures are logged to stderr but never returned as errors.
func (s *SQLiteStore) maybeRemoveExport(entityType, id string) {
	if !s.exportEnabled {
		return
	}
	s.exportMu.Lock()
	defer s.exportMu.Unlock()
	if err := withCapturedExportEffect(s.db, s.dbPath, func(ctx context.Context, conn *sql.Conn) error {
		return publishMirror(ctx, conn, s.projectRoot, entityType, id, nil)
	}); err != nil {
		slog.Warn("export removal failed", "entity", entityType, "id", id, "error", err)
	}
}

// storeTx keeps the physical connection reserved until the transaction outcome
// is known. The embedded transaction can be borrowed by SQL helpers.
type storeTx struct {
	*sql.Tx
	conn         *sql.Conn
	ctx          context.Context
	ownsConn     bool
	releaseInbox func()
	// restoreWritable is set when this transaction turned query_only on for
	// its connection; finish turns it off before the connection is reused.
	restoreWritable bool
}

// refuseWrites makes SQLite refuse every write on this transaction's
// connection until the transaction finishes. A connection that is already
// read-only is left as it is.
func (tx *storeTx) refuseWrites(ctx context.Context) error {
	var already int
	if err := tx.QueryRowContext(ctx, "PRAGMA query_only").Scan(&already); err != nil {
		return fmt.Errorf("reading query_only: %w", err)
	}
	if already != 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		return fmt.Errorf("setting query_only: %w", err)
	}
	tx.restoreWritable = true
	return nil
}

func beginStoreTx(ctx context.Context, db *sql.DB, opts *sql.TxOptions) (*storeTx, error) {
	var conn *sql.Conn
	var release func()
	var err error
	if _, marked := escalation.InboxBudgetCutoff(ctx); marked {
		conn, release, err = pinInboxConnection(ctx, db, inboxSDLC)
	} else {
		conn, err = db.Conn(ctx)
	}
	if err != nil {
		return nil, fmt.Errorf("reserving transaction connection: %w", err)
	}
	tx, err := BeginConnTx(ctx, conn, opts)
	if err != nil {
		if release != nil {
			release()
		} else {
			_ = conn.Close()
		}
		return nil, escalation.InboxAcquisitionError(ctx, inboxSDLC, err, false)
	}
	tx.releaseInbox = release
	tx.ownsConn = true
	return tx, nil
}

// BeginConnTx starts a transaction on a connection reserved by the caller.
// The caller retains the reservation for connection-local cleanup. A failed
// commit discards the connection, so subsequent cleanup may see sql.ErrConnDone.
func BeginConnTx(ctx context.Context, conn *sql.Conn, opts *sql.TxOptions) (*storeTx, error) {
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: tx, conn: conn, ctx: ctx}, nil
}

func (tx *storeTx) Commit() error {
	err := tx.Tx.Commit()
	tx.finish(err, err != nil)
	return err
}

func (tx *storeTx) Rollback() error {
	err := tx.Tx.Rollback()
	tx.finish(err, false)
	return err
}

func (tx *storeTx) finish(err error, discard bool) {
	conn, ownsConn := tx.conn, tx.ownsConn
	releaseInbox := tx.releaseInbox
	tx.releaseInbox = nil
	restoreWritable := tx.restoreWritable
	tx.ownsConn, tx.restoreWritable = false, false
	release := func() {
		if restoreWritable {
			// query_only is connection state. A connection that cannot be
			// made writable again must not return to the pool.
			if _, restoreErr := conn.ExecContext(context.WithoutCancel(tx.ctx), "PRAGMA query_only=OFF"); restoreErr != nil {
				discard = true
			}
		}
		if discard {
			// SQLite can leave the transaction open after a failed COMMIT.
			// Keep that connection out of the pool.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		if releaseInbox != nil {
			releaseInbox()
		} else if ownsConn {
			_ = conn.Close()
		}
	}
	if ctxErr := tx.ctx.Err(); ownsConn && ctxErr != nil && (err == sql.ErrTxDone || err == ctxErr) {
		// database/sql may already own the rollback. Raw and Close can wait
		// for that rollback, so keep the reservation until it resolves
		// without making the canceled request join it.
		go release()
		return
	}
	release()
}

// WithTx executes fn within a write transaction. The writer is taken before
// fn runs: a deferred transaction that reads first cannot upgrade once another
// process has committed after its read (SQLITE_BUSY_SNAPSHOT, which
// busy_timeout does not retry). If fn returns an error, the transaction is
// rolled back; otherwise it is committed.
func (s *SQLiteStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	if ctx.Value(ownTxMark{}) != nil {
		return s.withTx(ctx, txOptimistic, fn)
	}
	return s.withTx(ctx, txWrite, fn)
}

func (s *SQLiteStore) withTx(ctx context.Context, kind txKind, fn func(storage.Store) error) (result error) {
	attempt := mutationAttemptFromContext(ctx)
	if attempt != nil {
		attempt.begins++
	}
	tx, err := beginStoreTx(ctx, s.db, nil)
	if err != nil {
		if attempt != nil {
			attempt.cause = err
		}
		return fmt.Errorf("beginning transaction: %w", err)
	}
	if attempt != nil {
		attempt.begun = true
	}
	var canceledBeforeCommit bool
	defer func() {
		rollbackErr := tx.Rollback()
		// If database/sql already took ownership of rollback, retain its
		// ErrTxDone alongside cancellation without waiting for it to finish.
		if canceledBeforeCommit && rollbackErr != nil {
			result = errors.Join(result, rollbackErr)
		}
		if attempt != nil {
			attempt.rollbackSeen, attempt.rollbackErr = true, rollbackErr
		}
	}()

	txs := &txStore{
		bodyCtx:       ctx,
		tx:            tx.Tx,
		sourceDB:      s.db,
		workflowRoot:  s.WorkflowProjectRoot(),
		projectRoot:   s.projectRoot,
		exportEnabled: s.exportEnabled,
		exportMu:      &s.exportMu,
	}
	if err := kind.prepare(ctx, tx, txs); err != nil {
		if attempt != nil {
			attempt.cause = err
		}
		return escalation.InboxAcquisitionError(ctx, inboxSDLC, err, false)
	}
	err = fn(txs)
	if err == nil {
		// The parent can be done while sql.Tx.Commit still sees a live child.
		// Check it before recording commit entry, even for best-effort bodies.
		err = ctx.Err()
		canceledBeforeCommit = err != nil
	}
	if err != nil {
		if attempt != nil {
			attempt.cause = err
		}
		return decisionClaimError(kind.explain(err))
	}
	if attempt != nil {
		attempt.commitEntered = true
	}
	err = leaseCommitError(ctx, tx.Commit())
	if err != nil {
		if attempt != nil {
			attempt.cause = err
		}
		return fmt.Errorf("committing transaction: %w", err)
	}
	// Commit has released the pool's only connection before these effects run.
	for _, fn := range txs.postCommit {
		fn()
	}
	return nil
}

// txStore is a transactional wrapper that implements storage.Store.
// It delegates all queries to the underlying *sql.Tx.
// Export side effects are buffered and only executed after a successful commit.
type txStore struct {
	bodyCtx          context.Context
	sourceDB         *sql.DB
	workflowRoot     string
	dispatchMutation *dispatchMutationProof
	decisionMode     bool
	writerReserved   bool
	tx               *sql.Tx
	projectRoot      string
	exportEnabled    bool
	exportMu         *sync.Mutex // shared with parent SQLiteStore for ordering guarantee
	postCommit       []func()    // buffered side effects executed after commit
}

// Compile-time check that txStore implements storage.Store.
var _ storage.Store = (*txStore)(nil)

func (t *txStore) WorkflowProjectRoot() string { return t.workflowRoot }

// Close is a no-op for txStore; the transaction lifecycle is managed by WithTx.
func (t *txStore) Close() error {
	return nil
}

// WithTx is not supported within an existing transaction.
func (t *txStore) WithTx(_ context.Context, _ func(storage.Store) error) error {
	return errors.New("nested transactions are not supported")
}

// InAmbientTransaction reports that this handle is itself an open write
// transaction. Callers that must add their writes to the surrounding
// transaction (rather than open a nested one) check for it.
func (t *txStore) InAmbientTransaction() bool { return true }

// maybeExport buffers a JSON export write to execute after the transaction commits.
// The shared exportMu mutex serializes file writes for ordering guarantee.
func (t *txStore) maybeExport(entityType, id string, v any) {
	if !t.exportEnabled {
		return
	}
	path, err := t.exportSourcePath()
	if err != nil {
		slog.Warn("export source unavailable", "error", err)
		return
	}
	t.postCommit = append(t.postCommit, func() {
		t.exportMu.Lock()
		defer t.exportMu.Unlock()
		if err := withCapturedExportEffect(t.sourceDB, path, func(ctx context.Context, conn *sql.Conn) error {
			return publishMirror(ctx, conn, t.projectRoot, entityType, id, v)
		}); err != nil {
			slog.Warn("export failed", "entity", entityType, "id", id, "error", err)
		}
	})
}

// maybeRemoveExport buffers a JSON export removal to execute after the transaction commits.
// The shared exportMu mutex serializes file writes for ordering guarantee.
func (t *txStore) maybeRemoveExport(entityType, id string) {
	if !t.exportEnabled {
		return
	}
	path, err := t.exportSourcePath()
	if err != nil {
		slog.Warn("export source unavailable", "error", err)
		return
	}
	t.postCommit = append(t.postCommit, func() {
		t.exportMu.Lock()
		defer t.exportMu.Unlock()
		if err := withCapturedExportEffect(t.sourceDB, path, func(ctx context.Context, conn *sql.Conn) error {
			return publishMirror(ctx, conn, t.projectRoot, entityType, id, nil)
		}); err != nil {
			slog.Warn("export removal failed", "entity", entityType, "id", id, "error", err)
		}
	})
}
