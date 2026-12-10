package quest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/storepaths"

	_ "modernc.org/sqlite"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/sqlpaging"
	"wefthq.dev/weft/core/timefmt"
)

// ErrNotFound is returned by GetQuest / GetStrand when the id does not exist.
// Exposed as a sentinel so callers can errors.Is-check it uniformly without
// string matching.
var ErrNotFound = errors.New("quest record not found")

// memoryPath is the SQLite sentinel for an in-memory database. When dbPath is
// this value the store skips parent-directory creation.
const memoryPath = ":memory:"

// execer is the subset of *sql.DB used to materialize the schema, allowing the
// same routine to run against a DB or a transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Store manages quest, strand, and quest-journal records in a dedicated SQLite
// database (.weft/quest.db) independent of the main project database.
type Store struct {
	db *sql.DB
}

// questConnectionPragmas configures every connection of the quest store through
// the DSN. database/sql replaces a connection the driver reports bad, so these
// must not be set once with db.Exec: a replacement would otherwise run with no
// busy handler and no foreign-key enforcement for the rest of the process.
const questConnectionPragmas = "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"

// NewStore opens (or creates) the SQLite database at dbPath and initializes the
// quest schema. Parent directories are created as needed. Use ":memory:" for
// in-memory testing. The caller is responsible for resolving dbPath (e.g.
// filepath.Join(projectRoot, ".weft", "quest.db")); this store is independent
// of any particular project layout.
func NewStore(dbPath string) (*Store, error) {
	var destination *storepaths.CheckedDestination
	fresh := true
	if dbPath != memoryPath {
		var err error
		destination, err = storepaths.RefuseProtectedDestination(dbPath, nil, QuestDestinationKind)
		if err != nil {
			return nil, err
		}
		defer func() { _ = destination.Close() }()
		fresh = destination.Fresh()
		if err = destination.Root.MkdirAll(filepath.Dir(destination.Name), 0755); err != nil {
			return nil, err
		}
		flags := os.O_RDWR
		if fresh {
			flags |= os.O_CREATE | os.O_EXCL
		}
		file, err := destination.Root.OpenFile(destination.Name, flags, 0600)
		if err != nil {
			return nil, err
		}
		err = destination.VerifyFile(file)
		err = errors.Join(err, file.Close())
		if err != nil {
			return nil, err
		}
		dbPath = sqliteuri.File(destination.Path, "mode=rw&"+questConnectionPragmas)
	} else {
		dbPath = "file::memory:?" + questConnectionPragmas
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("opening quest database: %w", err)
	}

	// A single connection avoids WAL/pragma races and keeps an in-memory DB
	// (which is per-connection) consistent across calls.
	db.SetMaxOpenConns(1)
	// Validate the actual native connection before any mode or initializer
	// effect. This unpublished, single-connection pool retains that open.
	if err = checkQuestKind(context.Background(), db, fresh); err != nil {
		_ = db.Close()
		return nil, err
	}
	if destination != nil {
		if err = destination.VerifyPath(); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	// Set pragmas and verify each took effect. foreign_keys is per-connection
	// and OFF by default in SQLite; verifying it is on is the primary guard
	// against silently unenforced FK relationships. ORDER MATTERS: busy_timeout
	// must be in place before the journal_mode switch; the DSN sets it on every
	// connection before any statement. Switching to WAL takes an
	// exclusive lock on the file, and NewStore runs while other connections may
	// already hold the same quest.db (a second weft process, a reader), so a
	// shared read lock can be held across the switch. With a busy timeout already
	// installed the switch waits for that lock; without one the switch fails
	// immediately with SQLITE_BUSY, NewStore returns an error, and the caller
	// cannot open its own quest store.
	pragmas := []struct {
		set    string
		verify string
		expect string
	}{
		{"", "PRAGMA busy_timeout", "5000"}, // Set on every connection by the DSN.
		{"PRAGMA journal_mode=WAL", "PRAGMA journal_mode", "wal"},
		{"", "PRAGMA foreign_keys", "1"}, // Set on every connection by the DSN.
	}
	for _, p := range pragmas {
		var got string
		if p.set != "" {
			// journal_mode=WAL returns the resulting mode as a row.
			if err := db.QueryRow(p.set).Scan(&got); err != nil {
				_ = db.Close()
				return nil, fmt.Errorf("setting pragma %q: %w", p.set, err)
			}
		}
		if err := db.QueryRow(p.verify).Scan(&got); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("verifying pragma %q: %w", p.verify, err)
		}
		if got != p.expect {
			_ = db.Close()
			return nil, fmt.Errorf("pragma %q: expected %q, got %q", p.verify, p.expect, got)
		}
	}

	if err := initSchema(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := migrateSchema(context.Background(), db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{db: db}, nil
}

// Close closes the underlying database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// generateID produces a cryptographically random opaque quest-local ID.
// Callers must not parse it.
func generateID() string {
	return rand.Text()
}

// nullString maps an empty string to SQL NULL and a non-empty string to a valid
// NullString, used for optional TEXT columns (parent ids, strand_id).
func nullString(v string) sql.NullString {
	if v == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: v, Valid: true}
}

// parseTime accepts both fixed-width and legacy variable-precision timestamps.
func parseTime(field, value string) (time.Time, error) {
	t, err := timefmt.Parse(value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing %s %q: %w", field, value, err)
	}
	return t, nil
}

// parseNullTime accepts both fixed-width and legacy variable-precision
// timestamps; a NULL yields nil.
func parseNullTime(field string, ns sql.NullString) (*time.Time, error) {
	if !ns.Valid {
		return nil, nil
	}
	t, err := parseTime(field, ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// nullStringPtr converts a NullString to a *string (nil when NULL).
func nullStringPtr(ns sql.NullString) *string {
	if !ns.Valid {
		return nil
	}
	v := ns.String
	return &v
}

// scanner is implemented by both *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...any) error
}

// ---- Quests ----

// CreateQuest inserts a new quest and returns it with generated id and
// timestamps populated. An empty Workstream defaults to "main"; status is set
// to active.
func (s *Store) CreateQuest(ctx context.Context, p CreateQuest) (*Quest, error) {
	id := generateID()
	now := time.Now().UTC()
	workstream := p.Workstream
	if workstream == "" {
		workstream = "main"
	}

	q := &Quest{
		ID:          id,
		Workstream:  workstream,
		Name:        p.Name,
		Description: p.Description,
		Status:      QuestStatusActive,
		TokenBudget: p.TokenBudget,
		TokensUsed:  0,
		Summary:     "",
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if p.ParentQuestID != "" {
		pq := p.ParentQuestID
		q.ParentQuestID = &pq
	}
	q.StackPosition = p.StackPosition

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO quests
		    (id, workstream, name, description, status, token_budget, tokens_used,
		     parent_quest_id, stack_position, summary, stowed_at, archived_at,
		     created_at, updated_at, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		q.ID, q.Workstream, q.Name, q.Description, string(q.Status),
		q.TokenBudget, q.TokensUsed, nullString(p.ParentQuestID), q.StackPosition,
		q.Summary, nil, nil,
		timefmt.Format(now), timefmt.Format(now), nil,
	)
	if err != nil {
		return nil, fmt.Errorf("inserting quest: %w", err)
	}
	return q, nil
}

const questColumns = `id, workstream, name, description, status, token_budget, tokens_used,
	parent_quest_id, stack_position, summary, stowed_at, archived_at,
	created_at, updated_at, completed_at`

func scanQuest(sc scanner) (*Quest, error) {
	var (
		q            Quest
		status       string
		parentQuest  sql.NullString
		stackPos     sql.NullInt64
		stowedAt     sql.NullString
		archivedAt   sql.NullString
		createdAtStr string
		updatedAtStr string
		completedAt  sql.NullString
	)
	if err := sc.Scan(
		&q.ID, &q.Workstream, &q.Name, &q.Description, &status,
		&q.TokenBudget, &q.TokensUsed, &parentQuest, &stackPos, &q.Summary,
		&stowedAt, &archivedAt, &createdAtStr, &updatedAtStr, &completedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning quest: %w", err)
	}
	q.Status = QuestStatus(status)
	q.ParentQuestID = nullStringPtr(parentQuest)
	if stackPos.Valid {
		v := int(stackPos.Int64)
		q.StackPosition = &v
	}
	var err error
	if q.StowedAt, err = parseNullTime("stowed_at", stowedAt); err != nil {
		return nil, err
	}
	if q.ArchivedAt, err = parseNullTime("archived_at", archivedAt); err != nil {
		return nil, err
	}
	if q.CreatedAt, err = parseTime("created_at", createdAtStr); err != nil {
		return nil, err
	}
	if q.UpdatedAt, err = parseTime("updated_at", updatedAtStr); err != nil {
		return nil, err
	}
	if q.CompletedAt, err = parseNullTime("completed_at", completedAt); err != nil {
		return nil, err
	}
	return &q, nil
}

// GetQuest retrieves a single quest by id, returning ErrNotFound if absent.
func (s *Store) GetQuest(ctx context.Context, id string) (*Quest, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+questColumns+` FROM quests WHERE id = ?`, id)
	return scanQuest(row)
}

// ListQuests returns all quests ordered by creation time ASCENDING. This is the
// Wave-1 unfiltered contract (earliest first); the interactive stack helpers
// use ListQuestsFiltered, which orders newest-first for LIFO semantics.
// rowid preserves insertion order for timestamp ties, keeping the Wave-1 and
// migration-cutover reads faithful to the earliest-first contract.
func (s *Store) ListQuests(ctx context.Context) ([]*Quest, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+questColumns+` FROM quests ORDER BY created_at ASC, rowid ASC`)
	if err != nil {
		return nil, fmt.Errorf("querying quests: %w", err)
	}
	defer func() { _ = rows.Close() }()
	result := []*Quest{}
	for rows.Next() {
		q, err := scanQuest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, q)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating quests: %w", err)
	}
	return result, nil
}

// ListQuestsFiltered returns quests matching the filter, ordered by creation
// time DESCENDING (newest first). The descending order is load-bearing: it
// mirrors plugins/weft-local/internal/storage/sqlite so the LIFO stack helpers
// (getActiveStack -> findActive, done's fallback resume, switch's match
// priority) observe the most recent quest first. Zero-value filter fields are
// not applied. UpdatedBefore, when set, restricts to quests whose updated_at is
// strictly before the given time (used by the decay lifecycle). Limit/Offset
// page through core/sqlpaging: a positive Limit caps rows, and a positive
// Offset skips rows with or without a Limit. rowid DESC preserves insertion
// chronology within timestamp ties; without it, the LIFO selectors can choose
// the wrong quest and LIMIT/OFFSET can skip or duplicate tied rows across pages.
func (s *Store) ListQuestsFiltered(ctx context.Context, filter QuestFilter) ([]*Quest, error) {
	query := `SELECT ` + questColumns + ` FROM quests`
	var conds []string
	var args []any
	if filter.Workstream != "" {
		conds = append(conds, "workstream = ?")
		args = append(args, filter.Workstream)
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, string(filter.Status))
	}
	if filter.UpdatedBefore != nil {
		conds = append(conds, "updated_at < ?")
		args = append(args, timefmt.Format(*filter.UpdatedBefore))
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY created_at DESC, rowid DESC"
	query, args = sqlpaging.Append(query, args, filter.Limit, filter.Offset)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying quests: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []*Quest{}
	for rows.Next() {
		q, err := scanQuest(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, q)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating quests: %w", err)
	}
	return result, nil
}

// UpdateQuest applies a partial update to the quest with the given id and
// returns the updated row. Nil fields are left unchanged; **T fields set to a
// non-nil pointer to a nil value clear the column to SQL NULL. updated_at is
// always refreshed.
//
// The write is guarded by an optimistic-concurrency check on updated_at
// (WHERE id = ? AND updated_at = ?), mirroring
// plugins/weft-local/internal/storage/sqlite so two racing mutations to the
// same quest cannot both succeed and double-transition its state. Returns
// ErrNotFound when the id does not exist and apperrors.ErrConflict when a
// concurrent update moved updated_at out from under this call.
func (s *Store) UpdateQuest(ctx context.Context, id string, p UpdateQuest) (*Quest, error) {
	// Read the current row first so a missing id is a clean ErrNotFound (not a
	// zero-rows OCC conflict) and to capture the updated_at the OCC guard pins.
	current, err := s.GetQuest(ctx, id)
	if err != nil {
		return nil, err
	}

	var sets []string
	var args []any

	if p.Name != nil {
		sets = append(sets, "name = ?")
		args = append(args, *p.Name)
	}
	if p.Description != nil {
		sets = append(sets, "description = ?")
		args = append(args, *p.Description)
	}
	if p.Status != nil {
		sets = append(sets, "status = ?")
		args = append(args, string(*p.Status))
	}
	if p.TokenBudget != nil {
		sets = append(sets, "token_budget = ?")
		args = append(args, *p.TokenBudget)
	}
	if p.TokensUsed != nil {
		sets = append(sets, "tokens_used = ?")
		args = append(args, *p.TokensUsed)
	}
	if p.ParentQuestID != nil {
		sets = append(sets, "parent_quest_id = ?")
		if *p.ParentQuestID == nil {
			args = append(args, nil)
		} else {
			// An empty string means "no parent": normalize it to SQL NULL
			// exactly as CreateQuest does. Writing '' verbatim would fail the
			// self-referential FK (no quest has id '') when foreign_keys=ON.
			args = append(args, nullString(**p.ParentQuestID))
		}
	}
	if p.StackPosition != nil {
		sets = append(sets, "stack_position = ?")
		if *p.StackPosition == nil {
			args = append(args, nil)
		} else {
			args = append(args, **p.StackPosition)
		}
	}
	if p.Summary != nil {
		sets = append(sets, "summary = ?")
		args = append(args, *p.Summary)
	}
	if p.StowedAt != nil {
		sets = append(sets, "stowed_at = ?")
		args = append(args, nullableTimeArg(*p.StowedAt))
	}
	if p.ArchivedAt != nil {
		sets = append(sets, "archived_at = ?")
		args = append(args, nullableTimeArg(*p.ArchivedAt))
	}
	if p.CompletedAt != nil {
		sets = append(sets, "completed_at = ?")
		args = append(args, nullableTimeArg(*p.CompletedAt))
	}

	// updated_at is always refreshed so the decay lifecycle and last-activity
	// ordering observe the mutation, even when only NULL-clears were requested.
	sets = append(sets, "updated_at = ?")
	args = append(args, timefmt.Format(time.Now()))

	// OCC guard: pin the row on the updated_at we just read. A concurrent
	// mutation bumps updated_at, so this UPDATE matches zero rows -> ErrConflict.
	args = append(args, id, timefmt.Format(current.UpdatedAt))
	res, err := s.db.ExecContext(ctx,
		`UPDATE quests SET `+strings.Join(sets, ", ")+` WHERE id = ? AND updated_at = ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("updating quest: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("updating quest: rows affected: %w", err)
	}
	if affected == 0 {
		return nil, fmt.Errorf("quest %s was concurrently modified: %w", id, apperrors.ErrConflict)
	}
	return s.GetQuest(ctx, id)
}

// nullableTimeArg delegates nullable timestamp SQL arguments to the canonical
// fixed-width formatter.
func nullableTimeArg(t *time.Time) any {
	return timefmt.FormatNullable(t)
}

// ---- Strands ----

// CreateStrand inserts a new strand under a quest and returns it with generated
// id and timestamps populated. status is set to active. The FK to quests is
// enforced, so a non-existent QuestID yields an error.
func (s *Store) CreateStrand(ctx context.Context, p CreateStrand) (*Strand, error) {
	id := generateID()
	now := time.Now().UTC()

	st := &Strand{
		ID:          id,
		QuestID:     p.QuestID,
		Name:        p.Name,
		Description: p.Description,
		Status:      StrandStatusActive,
		TokenBudget: p.TokenBudget,
		TokensUsed:  0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if p.ParentStrandID != "" {
		ps := p.ParentStrandID
		st.ParentStrandID = &ps
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO strands
		    (id, quest_id, name, description, status, token_budget, tokens_used,
		     parent_strand_id, created_at, updated_at, completed_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		st.ID, st.QuestID, st.Name, st.Description, string(st.Status),
		st.TokenBudget, st.TokensUsed, nullString(p.ParentStrandID),
		timefmt.Format(now), timefmt.Format(now), nil, nil,
	)
	if err != nil {
		return nil, fmt.Errorf("inserting strand: %w", err)
	}
	return st, nil
}

const strandColumns = `id, quest_id, name, description, status, token_budget, tokens_used,
	parent_strand_id, created_at, updated_at, completed_at, archived_at`

func scanStrand(sc scanner) (*Strand, error) {
	var (
		st           Strand
		status       string
		parentStrand sql.NullString
		createdAtStr string
		updatedAtStr string
		completedAt  sql.NullString
		archivedAt   sql.NullString
	)
	if err := sc.Scan(
		&st.ID, &st.QuestID, &st.Name, &st.Description, &status,
		&st.TokenBudget, &st.TokensUsed, &parentStrand,
		&createdAtStr, &updatedAtStr, &completedAt, &archivedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning strand: %w", err)
	}
	st.Status = StrandStatus(status)
	st.ParentStrandID = nullStringPtr(parentStrand)
	var err error
	if st.CreatedAt, err = parseTime("created_at", createdAtStr); err != nil {
		return nil, err
	}
	if st.UpdatedAt, err = parseTime("updated_at", updatedAtStr); err != nil {
		return nil, err
	}
	if st.CompletedAt, err = parseNullTime("completed_at", completedAt); err != nil {
		return nil, err
	}
	if st.ArchivedAt, err = parseNullTime("archived_at", archivedAt); err != nil {
		return nil, err
	}
	return &st, nil
}

// GetStrand retrieves a single strand by id, returning ErrNotFound if absent.
func (s *Store) GetStrand(ctx context.Context, id string) (*Strand, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+strandColumns+` FROM strands WHERE id = ?`, id)
	return scanStrand(row)
}

// ListStrandsByQuest returns the strands belonging to a quest, ordered by
// creation time ascending. rowid preserves insertion order for timestamp ties,
// matching the append-only quest journal read below.
func (s *Store) ListStrandsByQuest(ctx context.Context, questID string) ([]*Strand, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+strandColumns+` FROM strands WHERE quest_id = ? ORDER BY created_at ASC, rowid ASC`,
		questID)
	if err != nil {
		return nil, fmt.Errorf("querying strands: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []*Strand{}
	for rows.Next() {
		st, err := scanStrand(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating strands: %w", err)
	}
	return result, nil
}

// ---- Quest journal (append-only) ----

// AppendJournalEntry inserts a new immutable journal entry and returns it with
// generated id and timestamp populated. An empty StrandID stores SQL NULL; an
// empty PayloadJSON defaults to "{}". The FK to quests is enforced.
func (s *Store) AppendJournalEntry(ctx context.Context, p CreateQuestJournalEntry) (*QuestJournalEntry, error) {
	id := generateID()
	now := time.Now().UTC()
	payload := p.PayloadJSON
	if payload == "" {
		payload = "{}"
	}

	_, err := s.db.ExecContext(ctx,
		`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		id, p.QuestID, nullString(p.StrandID), p.EventType, payload,
		timefmt.Format(now),
	)
	if err != nil {
		return nil, fmt.Errorf("inserting quest journal entry: %w", err)
	}
	return &QuestJournalEntry{
		ID:          id,
		QuestID:     p.QuestID,
		StrandID:    p.StrandID,
		EventType:   p.EventType,
		PayloadJSON: payload,
		CreatedAt:   now,
	}, nil
}

func scanJournalEntry(sc scanner) (*QuestJournalEntry, error) {
	var (
		e            QuestJournalEntry
		strandID     sql.NullString
		createdAtStr string
	)
	if err := sc.Scan(
		&e.ID, &e.QuestID, &strandID, &e.EventType, &e.PayloadJSON, &createdAtStr,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning quest journal entry: %w", err)
	}
	if strandID.Valid {
		e.StrandID = strandID.String
	}
	var err error
	if e.CreatedAt, err = parseTime("created_at", createdAtStr); err != nil {
		return nil, err
	}
	return &e, nil
}

// ListJournalByQuest returns the journal entries for a quest ordered by
// creation time ascending. created_at is written via timefmt.Format (fixed-width
// UTC nanoseconds), so lexical byte order equals chronological order for
// distinct instants — that is what makes this ORDER BY correct. Historically
// these were written with time.RFC3339Nano, which trims trailing fractional
// zeros to variable width; distinct instants then sorted backwards (e.g. .1Z
// after .12Z) and no rowid tiebreak could fix it, because a tiebreak only
// disambiguates equal keys. The rowid ASC tiebreak is retained solely to give a
// deterministic total order among rows whose created_at is exactly equal
// (rapid successive appends). See core/timefmt and the quest.db timestamp
// normalization migration.
func (s *Store) ListJournalByQuest(ctx context.Context, questID string) ([]*QuestJournalEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, quest_id, strand_id, event_type, payload_json, created_at
		 FROM quest_journal WHERE quest_id = ? ORDER BY created_at ASC, rowid ASC`,
		questID)
	if err != nil {
		return nil, fmt.Errorf("querying quest journal: %w", err)
	}
	defer func() { _ = rows.Close() }()

	result := []*QuestJournalEntry{}
	for rows.Next() {
		e, err := scanJournalEntry(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating quest journal: %w", err)
	}
	return result, nil
}

// QuestDestinationKind is the owner's existing-only, read-only own-kind proof.
// It initializes, repairs, migrates and changes modes nowhere. Other owners'
// reserved names and every unknown/mixed schema refuse before NewStore.
func QuestDestinationKind(path string, file *os.File) (err error) {
	base := filepath.Base(path)
	if strings.EqualFold(base, storepaths.DaemonDBFileName) || strings.EqualFold(base, storepaths.ProjectDBFileName) {
		return storepaths.ErrProtectedDestination
	}
	if file == nil {
		return nil
	}
	info, err := file.Stat()
	if err != nil || info.Size() == 0 {
		return storepaths.ErrProtectedDestination
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = checkQuestKind(context.Background(), tx, false); err != nil {
		return err
	}
	current, err := os.Stat(path)
	if err != nil || !os.SameFile(info, current) {
		return storepaths.ErrProtectedDestination
	}
	return tx.Commit()
}

type questKindReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var questDefinitions = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS (\w+) \((.*?)\);`).FindAllStringSubmatch(schema, -1)

// Both released versions use this table family; version 2 only normalizes
// timestamps. Membership comes from schema, not its enum-rendered DDL text.
var questTableSet = func() map[string]bool {
	names := make(map[string]bool, len(questDefinitions))
	for _, definition := range questDefinitions {
		names[strings.ToLower(definition[1])] = true
	}
	return names
}()

func checkQuestKind(ctx context.Context, q questKindReader, fresh bool) error {
	rows, err := q.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND substr(lower(name),1,7) <> 'sqlite_' ORDER BY name`)
	if err != nil {
		return err
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			return errors.Join(err, rows.Close())
		}
		tables[strings.ToLower(name)] = true
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if fresh {
		if len(tables) == 0 {
			return nil
		}
		return storepaths.ErrProtectedDestination
	}
	if !tables["_quest_meta"] {
		return storepaths.ErrProtectedDestination
	}
	var raw string
	if err = q.QueryRowContext(ctx, `SELECT value FROM _quest_meta WHERE key='schema_version'`).Scan(&raw); err != nil {
		return storepaths.ErrProtectedDestination
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 1 || version > SchemaVersion {
		return storepaths.ErrProtectedDestination
	}
	for name := range tables {
		if !questTableSet[name] {
			return storepaths.ErrProtectedDestination
		}
	}
	return nil
}
