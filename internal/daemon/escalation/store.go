// Package escalation provides storage for escalation records used by the
// weft daemon. Escalations are stored in a separate SQLite database
// (e.g., .weft/daemon.db) independent of the main project database.
package escalation

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"

	_ "modernc.org/sqlite"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/sqliteguard"
)

// ErrNotFound is returned by GetEscalation / ResolveEscalation when the
// escalation id does not exist. Exposed as a sentinel so callers
// can errors.Is-check it uniformly without string matching.
var ErrNotFound = errors.New("escalation not found")

// ErrEscalationRequired is returned when an escalation record is required but
// the caller supplied nil. Exposed as a sentinel so callers can errors.Is-check
// it instead of string matching.
var ErrEscalationRequired = errors.New("escalation is required")

// Escalation represents a request for human decision during task execution.
type Escalation struct {
	ID             string            `json:"id"`
	TaskID         string            `json:"task_id"`
	Question       string            `json:"question"`
	Options        []string          `json:"options"`
	Metadata       map[string]string `json:"metadata"`
	CreatedAt      time.Time         `json:"created_at"`
	ResolvedAt     *time.Time        `json:"resolved_at,omitempty"`
	Answer         string            `json:"answer"`
	ResolvedBy     string            `json:"resolved_by"`
	ExecutorName   string            `json:"executor_name"`
	ContextSummary string            `json:"context_summary"`
	WorktreePath   string            `json:"worktree_path"`
}

const escalationSchema = `
CREATE TABLE IF NOT EXISTS decision_inbox (
    id              TEXT PRIMARY KEY,
    task_id         TEXT NOT NULL,
    question        TEXT NOT NULL,
    options_json    TEXT NOT NULL DEFAULT '[]',
    metadata_json   TEXT NOT NULL DEFAULT '{}',
    created_at      TEXT NOT NULL,
    resolved_at     TEXT,
    answer          TEXT NOT NULL DEFAULT '',
    resolved_by     TEXT NOT NULL DEFAULT '',
    executor_name   TEXT NOT NULL DEFAULT '',
    context_summary TEXT NOT NULL DEFAULT '',
    worktree_path   TEXT NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_decision_inbox_task ON decision_inbox(task_id);
CREATE INDEX IF NOT EXISTS idx_decision_inbox_pending ON decision_inbox(resolved_at) WHERE resolved_at IS NULL;

CREATE TABLE IF NOT EXISTS _decision_inbox_meta (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
`

// escalationColumnMigrations describes columns introduced after the original
// escalations table shape. Keep escalationSchema's CREATE TABLE text stable for
// new databases; append any new migrated column here when it is added there.
var escalationColumnMigrations = []struct {
	column string
	ddl    string
}{
	{column: "metadata_json", ddl: "metadata_json TEXT NOT NULL DEFAULT '{}'"},
	{column: "context_summary", ddl: "context_summary TEXT NOT NULL DEFAULT ''"},
	{column: "worktree_path", ddl: "worktree_path TEXT NOT NULL DEFAULT ''"},
	{column: "resolved_by", ddl: "resolved_by TEXT NOT NULL DEFAULT ''"},
}

// Store manages escalation records in a SQLite database.
type Store struct {
	db *sql.DB
}

type escExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// NewStore opens (or creates) the SQLite database at dbPath and initializes
// the escalation schema. Use ":memory:" for in-memory testing.
func NewStore(dbPath string) (*Store, error) {
	return openStore(context.Background(), dbPath, 5000)
}

// OpenInbox opens under the caller's budget with SQLite lock waits disabled.
func OpenInbox(ctx context.Context, dbPath string, create bool) (*Store, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	if !create {
		absolute, err := filepath.Abs(dbPath)
		if err != nil {
			return nil, err
		}
		dbPath = sqliteuri.File(absolute, "mode=rw")
	}
	// Failed opens close their pool and roll back unfinished initialization.
	// Completed initialization steps are idempotent, so concurrent openers
	// can retry without sleeping inside SQLite past the request deadline.
	var last error
	for {
		if err := ctx.Err(); err != nil {
			return nil, InboxAcquisitionError(ctx, InboxStore, errors.Join(err, last), last != nil)
		}
		store, err := openStore(ctx, dbPath, 0)
		if !sqliteguard.IsContention(err) {
			if last != nil && errors.Is(err, context.DeadlineExceeded) {
				err = errors.Join(err, last)
			}
			return store, InboxAcquisitionError(ctx, InboxStore, err, false)
		}
		last = err
		waitInboxRetry(ctx)
	}
}

func openStore(ctx context.Context, dbPath string, busyMillis int) (*Store, error) {
	if err := inboxschema.ProbeDSN(ctx, dbPath, busyMillis); err != nil {
		return nil, err
	}
	busy := strconv.Itoa(busyMillis)
	// Every connection, including one the pool replaces (the WAL switch itself
	// discards its native connection), gets the busy handler before preflight
	// reads and lock-taking initialization, and enforces foreign keys.
	db, boundary, err := sqliteguard.Open(dbPath, "escalation_owner_control", []string{"PRAGMA busy_timeout=" + busy, "PRAGMA foreign_keys=ON"})
	if err != nil {
		return nil, fmt.Errorf("opening escalation database: %w", err)
	}

	db.SetMaxOpenConns(1)
	if err := checkOwnerOpen(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}

	boundary.BeginInitialization()
	// Reserve the native source before a journal-mode change. Warm pools keep
	// their mode without a repeated assignment. sqliteguard.StoreBudget may
	// replace the 5s production bound in a test binary only.
	walCtx, cancelWAL := context.WithTimeout(ctx, sqliteguard.StoreBudget(5*time.Second))
	var mode string
	err = db.QueryRowContext(walCtx, "PRAGMA journal_mode").Scan(&mode)
	if err == nil && mode != "wal" && mode != "memory" {
		err = sqliteguard.WithSourceWAL(walCtx, db, func(ctx context.Context, c *sql.Conn) error {
			return CheckMaintenanceWriter(sqliteguard.OwnerReadContext(ctx), c)
		})
	}
	cancelWAL()
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("switching escalation store to WAL: %w", err)
	}

	if err := initializeOwnerSchema(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initializing escalation schema: %w", err)
	}

	boundary.Enable()

	if err := normalizeTimestampsContext(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("normalizing escalation timestamps: %w", err)
	}

	return &Store{db: db}, nil
}

// normalizeTimestamps losslessly re-spells historical escalation timestamps
// into the canonical fixed-width UTC nanosecond form. A persistent meta flag
// gates the idempotent pass so databases are scanned only once, while the
// transaction makes both column updates and the flag stamp atomic. This mirrors
// weft-local's v40->v41 normalization: parsed instants do not change, but their
// byte ordering becomes identical to chronological ordering.
func normalizeTimestampsContext(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("pinning normalization connection: %w", err)
	}
	defer func() { _ = conn.Close() }()
	// Acquire write intent BEFORE reading the marker. A deferred read snapshot
	// cannot upgrade after another opener commits (BUSY_SNAPSHOT bypasses the
	// busy handler). All statements must use this same pinned connection.
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("beginning normalization transaction: %w", err)
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK") }()

	var normalized string
	err = conn.QueryRowContext(ctx,
		`SELECT value FROM _decision_inbox_meta WHERE key = 'timestamps_normalized'`,
	).Scan(&normalized)
	switch {
	case err == nil && normalized == "1":
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return fmt.Errorf("committing already-normalized check: %w", err)
		}
		return nil
	case err == nil:
		// A non-"1" value deliberately falls through and reruns the pass.
	case errors.Is(err, sql.ErrNoRows):
		// No gate exists yet, so normalize the historical rows below.
	default:
		return fmt.Errorf("reading normalization flag: %w", err)
	}

	var totalSkipped int
	for _, column := range []string{"created_at", "resolved_at"} {
		skipped, err := normalizeTimestampColumn(ctx, conn, column)
		if err != nil {
			return fmt.Errorf("normalizing %s.%s: %w", HistoryTableName, column, err)
		}
		totalSkipped += skipped
	}

	if _, err := conn.ExecContext(ctx,
		`INSERT OR REPLACE INTO _decision_inbox_meta(key, value) VALUES('timestamps_normalized', '1')`,
	); err != nil {
		return fmt.Errorf("stamping normalization flag: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("committing normalization: %w", err)
	}

	if totalSkipped > 0 {
		slog.Warn("escalation timestamp normalization skipped unparseable values",
			"skipped_rows", totalSkipped)
	}
	return nil
}

// normalizeTimestampColumn rewrites one compile-time-selected escalation
// timestamp column and returns the number of unparseable values left unchanged.
func normalizeTimestampColumn(ctx context.Context, conn *sql.Conn, column string) (skipped int, err error) {
	// The column identifier comes only from normalizeTimestamps' compile-time
	// literal set, never user input.
	rows, err := conn.QueryContext(ctx, fmt.Sprintf(
		`SELECT rowid, %s FROM decision_inbox WHERE %s IS NOT NULL AND %s != ''`,
		column, column, column,
	))
	if err != nil {
		return 0, fmt.Errorf("selecting rows: %w", err)
	}

	type pendingUpdate struct {
		rowid int64
		value string
	}
	var updates []pendingUpdate

	for rows.Next() {
		var (
			rowid int64
			value string
		)
		if err := rows.Scan(&rowid, &value); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("scanning row: %w", err)
		}
		parsed, err := timefmt.Parse(value)
		if err != nil {
			slog.Warn("leaving unparseable escalation timestamp unchanged",
				"table", "decision_inbox", "column", column, "rowid", rowid,
				"value", value, "error", err)
			skipped++
			continue
		}
		fixed := timefmt.Format(parsed)
		if fixed != value {
			updates = append(updates, pendingUpdate{rowid: rowid, value: fixed})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, fmt.Errorf("iterating rows: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("closing rows: %w", err)
	}

	if len(updates) == 0 {
		return skipped, nil
	}

	stmt, err := conn.PrepareContext(ctx, fmt.Sprintf(
		`UPDATE decision_inbox SET %s = ? WHERE rowid = ?`, column,
	))
	if err != nil {
		return 0, fmt.Errorf("preparing update: %w", err)
	}
	defer func() { _ = stmt.Close() }()

	for _, update := range updates {
		if _, err := stmt.Exec(update.value, update.rowid); err != nil {
			return 0, fmt.Errorf("updating rowid %d: %w", update.rowid, err)
		}
	}
	return skipped, nil
}

// escalationColumnExists reports whether the escalations table already has a
// column with the given name, using PRAGMA table_info to inspect the live
// schema. The table name is a fixed internal literal, so it is safe to embed.
func escalationColumnExists(db schemaQueries, column string) (bool, error) {
	rows, err := db.Query(`PRAGMA table_info(decision_inbox)`)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}

// ensureEscalationColumn adds the column described by ddl only when it is not
// already present. ddl must include the column name plus its type/constraints
// (e.g. "worktree_path TEXT NOT NULL DEFAULT ”"); the NOT NULL DEFAULT clause
// is what lets ADD COLUMN succeed against an already-populated legacy table.
func ensureEscalationColumn(db schemaQueries, column, ddl string) error {
	exists, err := escalationColumnExists(db, column)
	if err != nil {
		return fmt.Errorf("checking column %q: %w", column, err)
	}
	if exists {
		return nil
	}
	if _, err := db.Exec(`ALTER TABLE decision_inbox ADD COLUMN ` + ddl); err != nil {
		return fmt.Errorf("adding column %q: %w", column, err)
	}
	return nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// generateID produces a cryptographically random daemon-local ID.
// Daemon-local escalation IDs are opaque strings; callers must not parse them.
func generateID() string {
	return rand.Text()
}

// CreateEscalation inserts a new escalation record and returns it with
// the generated ID and timestamps populated.
func (s *Store) CreateEscalation(ctx context.Context, esc *Escalation) (*Escalation, error) {
	if esc == nil {
		return nil, fmt.Errorf("CreateEscalation: %w", ErrEscalationRequired)
	}
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	id := generateID()
	now := time.Now().UTC()

	optionsJSON, err := json.Marshal(esc.Options)
	if err != nil {
		return nil, fmt.Errorf("marshaling options: %w", err)
	}
	metadataJSON, err := json.Marshal(esc.Metadata)
	if err != nil {
		return nil, fmt.Errorf("marshaling metadata: %w", err)
	}

	conn, release, err := PinInboxConnection(ctx, s.db, InboxStore)
	if err != nil {
		return nil, err
	}
	defer release()
	insert := func() error {
		_, err := conn.ExecContext(ctx,
			`INSERT INTO decision_inbox (id, task_id, question, options_json, metadata_json, created_at, executor_name, context_summary, worktree_path)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, esc.TaskID, esc.Question, string(optionsJSON), string(metadataJSON),
			timefmt.Format(now), esc.ExecutorName, esc.ContextSummary, esc.WorktreePath,
		)
		return err
	}
	if err := withInboxCreateWriter(ctx, conn, insert); err != nil {
		return nil, err
	}

	return &Escalation{
		ID:             id,
		TaskID:         esc.TaskID,
		Question:       esc.Question,
		Options:        esc.Options,
		Metadata:       cloneMetadata(esc.Metadata),
		CreatedAt:      now,
		ResolvedAt:     nil,
		Answer:         "",
		ExecutorName:   esc.ExecutorName,
		ContextSummary: esc.ContextSummary,
		WorktreePath:   esc.WorktreePath,
	}, nil
}

// InsertEscalation inserts an escalation using caller-supplied identity and
// timestamps. It is the fidelity-preserving data-portability import counterpart
// to CreateEscalation; live daemon flows should continue to use CreateEscalation
// so IDs and created_at are minted by the store.
func (s *Store) InsertEscalation(ctx context.Context, esc *Escalation) (*Escalation, error) {
	return insertEscalation(ctx, s.db, esc)
}

func insertEscalation(ctx context.Context, ex escExecer, esc *Escalation) (*Escalation, error) {
	if esc == nil {
		return nil, fmt.Errorf("InsertEscalation: %w", ErrEscalationRequired)
	}
	if esc.ID == "" {
		return nil, fmt.Errorf("InsertEscalation: id is required")
	}
	if esc.CreatedAt.IsZero() {
		return nil, fmt.Errorf("InsertEscalation: created_at is required")
	}

	optionsJSON, err := json.Marshal(esc.Options)
	if err != nil {
		return nil, fmt.Errorf("marshaling options: %w", err)
	}
	metadataJSON, err := json.Marshal(esc.Metadata)
	if err != nil {
		return nil, fmt.Errorf("marshaling metadata: %w", err)
	}

	resolvedAt := sql.NullString{}
	if esc.ResolvedAt != nil {
		resolvedAt = sql.NullString{String: timefmt.Format(*esc.ResolvedAt), Valid: true}
	}

	_, err = ex.ExecContext(ctx,
		`INSERT INTO decision_inbox (id, task_id, question, options_json, metadata_json, created_at, resolved_at, answer, resolved_by, executor_name, context_summary, worktree_path)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		esc.ID, esc.TaskID, esc.Question, string(optionsJSON), string(metadataJSON),
		timefmt.Format(esc.CreatedAt), resolvedAt, esc.Answer, esc.ResolvedBy,
		esc.ExecutorName, esc.ContextSummary, esc.WorktreePath,
	)
	if err != nil {
		return nil, fmt.Errorf("inserting escalation: %w", err)
	}

	var resolvedAtCopy *time.Time
	if esc.ResolvedAt != nil {
		t := *esc.ResolvedAt
		resolvedAtCopy = &t
	}

	return &Escalation{
		ID:             esc.ID,
		TaskID:         esc.TaskID,
		Question:       esc.Question,
		Options:        append([]string(nil), esc.Options...),
		Metadata:       cloneMetadata(esc.Metadata),
		CreatedAt:      esc.CreatedAt,
		ResolvedAt:     resolvedAtCopy,
		Answer:         esc.Answer,
		ResolvedBy:     esc.ResolvedBy,
		ExecutorName:   esc.ExecutorName,
		ContextSummary: esc.ContextSummary,
		WorktreePath:   esc.WorktreePath,
	}, nil
}

// ImportTx is an import-only transaction over daemon escalation storage.
// It is not goroutine-safe and must not be used by live daemon escalation
// creation paths, which should continue to call Store.CreateEscalation.
type ImportTx struct {
	tx *sql.Tx
}

// BeginImportTx starts an import transaction for fidelity-preserving
// InsertEscalation calls.
func (s *Store) BeginImportTx(ctx context.Context) (*ImportTx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin escalation import transaction: %w", err)
	}
	return &ImportTx{tx: tx}, nil
}

// InsertEscalation inserts an escalation through the import transaction using
// caller-supplied identity and timestamps.
func (t *ImportTx) InsertEscalation(ctx context.Context, esc *Escalation) (*Escalation, error) {
	if t == nil || t.tx == nil {
		return nil, fmt.Errorf("InsertEscalation: import transaction is not active")
	}
	return insertEscalation(ctx, t.tx, esc)
}

// Commit commits the import transaction.
func (t *ImportTx) Commit() error {
	if t == nil || t.tx == nil {
		return nil
	}
	if err := t.tx.Commit(); err != nil {
		if errors.Is(err, sql.ErrTxDone) {
			t.tx = nil
			return nil
		}
		return fmt.Errorf("commit escalation import transaction: %w", err)
	}
	t.tx = nil
	return nil
}

// Rollback rolls back the import transaction. It is safe to call repeatedly,
// after Commit, or on a nil transaction handle.
func (t *ImportTx) Rollback() error {
	if t == nil || t.tx == nil {
		return nil
	}
	if err := t.tx.Rollback(); err != nil {
		if errors.Is(err, sql.ErrTxDone) {
			t.tx = nil
			return nil
		}
		return fmt.Errorf("rollback escalation import transaction: %w", err)
	}
	t.tx = nil
	return nil
}

// ResolveEscalation sets the answer, resolver identity, and resolved_at
// timestamp for an escalation. resolvedBy records who answered (an agent id,
// operator marker, or a synthetic daemon actor); it is persisted so a later
// read or a post-restart resume can attribute the resolution. Returns an
// error if the escalation does not exist.
//
// The update and the read-back of the resolved row happen in a single
// `UPDATE ... RETURNING` statement so the returned record is the exact row
// written by this call — there is no read-after-write window for a concurrent
// writer to interleave (modernc.org/sqlite supports RETURNING). A missing id
// yields zero RETURNING rows, surfaced as ErrNotFound.
func (s *Store) ResolveEscalation(ctx context.Context, id, answer, resolvedBy string) (*Escalation, error) {
	now := time.Now().UTC()
	resolvedAt := timefmt.Format(now)

	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	row := conn.QueryRowContext(ctx,
		`UPDATE decision_inbox SET answer = ?, resolved_by = ?, resolved_at = ? WHERE id = ?
		 RETURNING id, task_id, question, options_json, metadata_json, created_at, resolved_at, answer, resolved_by, executor_name, context_summary, worktree_path`,
		answer, resolvedBy, resolvedAt, id,
	)

	esc, err := scanEscalation(row)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("escalation %q: %w", id, ErrNotFound)
		}
		return nil, InboxAcquisitionError(ctx, InboxStore, fmt.Errorf("resolving escalation: %w", err), false)
	}
	return esc, nil
}

// DeleteEscalation removes an escalation record. Missing IDs are treated as a
// successful no-op so callers can use this for best-effort rollback
// compensation.
func (s *Store) DeleteEscalation(ctx context.Context, id string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM decision_inbox WHERE id = ?`, id); err != nil {
		return fmt.Errorf("deleting escalation: %w", err)
	}
	return nil
}

// GetEscalation retrieves a single escalation by ID.
// Returns an error if not found.
func (s *Store) GetEscalation(ctx context.Context, id string) (*Escalation, error) {
	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	row := conn.QueryRowContext(ctx,
		`SELECT id, task_id, question, options_json, metadata_json, created_at, resolved_at, answer, resolved_by, executor_name, context_summary, worktree_path
		 FROM decision_inbox WHERE id = ?`, id,
	)
	esc, err := scanEscalation(row)
	return esc, InboxAcquisitionError(ctx, InboxStore, err, false)
}

// ListPendingEscalations returns all escalations that have not been resolved
// (resolved_at IS NULL), ordered by creation time ascending.
func (s *Store) ListPendingEscalations(ctx context.Context) ([]*Escalation, error) {
	return s.ListPendingEscalationsLimited(ctx, 0)
}

// ListPendingEscalationsLimited returns unresolved escalations ordered by
// creation time ascending. limit <= 0 returns all matching records.
func (s *Store) ListPendingEscalationsLimited(ctx context.Context, limit int) ([]*Escalation, error) {
	// rowid preserves insertion order for equal timestamps.
	// latestPendingEscalationForTask retains the first row on a strict
	// CreatedAt.After tie, so SQL order selects the escalation used for
	// redispatch; listEscalations may also append LIMIT, making total-order
	// membership deterministic.
	query := `SELECT id, task_id, question, options_json, metadata_json, created_at, resolved_at, answer, resolved_by, executor_name, context_summary, worktree_path
		 FROM decision_inbox WHERE resolved_at IS NULL ORDER BY created_at ASC, rowid ASC`
	return s.listEscalations(ctx, "pending escalations", query, limit)
}

// ListAllEscalations returns all escalations, resolved and unresolved, ordered
// by creation time ascending.
func (s *Store) ListAllEscalations(ctx context.Context) ([]*Escalation, error) {
	return s.ListAllEscalationsLimited(ctx, 0)
}

// ListAllEscalationsLimited returns all escalations ordered by creation time
// ascending. limit <= 0 returns all records.
func (s *Store) ListAllEscalationsLimited(ctx context.Context, limit int) ([]*Escalation, error) {
	// rowid matches the pending query's insertion-order tiebreak. The
	// interchange exporter reads interchangeRecordLimit+1 rows, so a total
	// order makes export content reproducible for the same database.
	query := `SELECT id, task_id, question, options_json, metadata_json, created_at, resolved_at, answer, resolved_by, executor_name, context_summary, worktree_path
		 FROM decision_inbox ORDER BY created_at ASC, rowid ASC`
	return s.listEscalations(ctx, "escalations", query, limit)
}

func (s *Store) listEscalations(ctx context.Context, label, query string, limit int) ([]*Escalation, error) {
	var args []any
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, InboxAcquisitionError(ctx, InboxStore, fmt.Errorf("querying %s: %w", label, err), false)
	}
	defer func() { _ = rows.Close() }()

	var result []*Escalation
	for rows.Next() {
		esc, err := scanEscalationRow(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, esc)
	}
	if err := rows.Err(); err != nil {
		return nil, InboxAcquisitionError(ctx, InboxStore, fmt.Errorf("iterating rows: %w", err), false)
	}

	// Return empty slice instead of nil for consistency.
	if result == nil {
		result = []*Escalation{}
	}
	return result, nil
}

// CountPendingEscalations returns the number of unresolved escalations.
func (s *Store) CountPendingEscalations(ctx context.Context) (int, error) {
	var count int
	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM decision_inbox WHERE resolved_at IS NULL`).Scan(&count); err != nil {
		return 0, InboxAcquisitionError(ctx, InboxStore, fmt.Errorf("counting pending escalations: %w", err), false)
	}
	return count, nil
}

// scanner is implemented by both *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

func scanEscalationRow(s scanner) (*Escalation, error) {
	var (
		esc          Escalation
		optionsJSON  string
		metadataJSON string
		createdAtStr string
		resolvedAt   sql.NullString
	)

	err := s.Scan(
		&esc.ID, &esc.TaskID, &esc.Question, &optionsJSON, &metadataJSON,
		&createdAtStr, &resolvedAt, &esc.Answer, &esc.ResolvedBy, &esc.ExecutorName,
		&esc.ContextSummary, &esc.WorktreePath,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning escalation: %w", err)
	}

	esc.CreatedAt, err = timefmt.Parse(createdAtStr)
	if err != nil {
		return nil, fmt.Errorf("parsing created_at: %w", err)
	}

	if resolvedAt.Valid {
		t, err := timefmt.Parse(resolvedAt.String)
		if err != nil {
			return nil, fmt.Errorf("parsing resolved_at: %w", err)
		}
		esc.ResolvedAt = &t
	}

	if err := json.Unmarshal([]byte(optionsJSON), &esc.Options); err != nil {
		return nil, fmt.Errorf("unmarshaling options: %w", err)
	}
	if err := json.Unmarshal([]byte(metadataJSON), &esc.Metadata); err != nil {
		return nil, fmt.Errorf("unmarshaling metadata: %w", err)
	}
	// Normalize empty collections to non-nil so callers see a consistent
	// shape regardless of how the row was stored (e.g. legacy NULL/"[]"/"{}").
	if esc.Options == nil {
		esc.Options = []string{}
	}
	if esc.Metadata == nil {
		esc.Metadata = map[string]string{}
	}

	return &esc, nil
}

func scanEscalation(row *sql.Row) (*Escalation, error) {
	return scanEscalationRow(row)
}

func cloneMetadata(in map[string]string) map[string]string {
	if len(in) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
