package quest

import (
	"context"
	"database/sql"
	"fmt"
)

// This file provides the verbatim-insert path used by the one-shot data
// cutover (internal/quest/migrate). Unlike CreateQuest/CreateStrand/
// AppendJournalEntry — which generate ids and timestamps — these helpers insert
// a full row with the id, created_at, updated_at and nullable values supplied by
// the caller, PRESERVING them byte-for-byte. They exist so historical quest rows
// copied out of the weft-local SDLC store keep their original identity and
// timestamps.
//
// Inserts run through a migration transaction that sets
// PRAGMA defer_foreign_keys=ON, so self-referential rows (parent_quest_id,
// parent_strand_id) can be inserted in any intra-batch order and valid
// FK cycles are accepted; the deferred foreign-key constraints are still
// validated at COMMIT. foreign_keys is never turned OFF: enforcement is only
// deferred to commit time, and a post-commit foreign_key_check (ForeignKeyCheck
// below) proves integrity.

// QuestRow is a quest row with every column carried verbatim. Nullable columns
// use sql.Null* so a source NULL round-trips as NULL rather than a zero value.
// Description and Summary are plain strings, not sql.NullString: the quest.db
// read path (scanQuest) treats these DEFAULT-empty columns as non-nullable, so
// the cutover must coalesce a source NULL to "" (done in the source SELECT).
type QuestRow struct {
	ID            string
	Workstream    string
	Name          string
	Description   string
	Status        string
	TokenBudget   int64
	TokensUsed    int64
	ParentQuestID sql.NullString
	StackPosition sql.NullInt64
	Summary       string
	StowedAt      sql.NullString
	ArchivedAt    sql.NullString
	CreatedAt     string
	UpdatedAt     string
	CompletedAt   sql.NullString
}

// StrandRow is a strand row carried verbatim.
type StrandRow struct {
	ID             string
	QuestID        string
	Name           string
	Description    string
	Status         string
	TokenBudget    int64
	TokensUsed     int64
	ParentStrandID sql.NullString
	CreatedAt      string
	UpdatedAt      string
	CompletedAt    sql.NullString
	ArchivedAt     sql.NullString
}

// JournalRow is a quest_journal row carried verbatim.
type JournalRow struct {
	ID          string
	QuestID     string
	StrandID    sql.NullString
	EventType   string
	PayloadJSON string
	CreatedAt   string
}

// FKViolation is one row returned by PRAGMA foreign_key_check. An empty slice
// from ForeignKeyCheck means the database has no foreign-key violations.
type FKViolation struct {
	Table  string // table containing the offending row
	RowID  int64  // rowid of the offending row (0 when the table is WITHOUT ROWID)
	Parent string // referenced table
	FKID   int64  // index of the failed foreign-key constraint
}

// MigrateTx is the handle passed to the MigrateInsert callback. Its Insert*
// methods write verbatim rows within the deferred-FK transaction.
type MigrateTx struct {
	tx  *sql.Tx
	ctx context.Context
}

// MigrateInsert runs fn inside a single transaction with
// PRAGMA defer_foreign_keys=ON so verbatim rows (including self-referential and
// out-of-order children) can be inserted regardless of intra-batch order. If fn
// returns an error the transaction is rolled back.
//
// Before committing, it runs PRAGMA foreign_key_check WITHIN the still-open
// transaction and rolls back if any violation is present. This is deliberate:
// with deferred foreign keys the SQLite driver reports a violation as a COMMIT
// error, but at that point database/sql treats the transaction as terminal and
// the offending rows can linger on the pooled connection (a plain Rollback is a
// no-op). Validating before COMMIT guarantees a genuine rollback and a precise
// error, so a partial/invalid batch can never be persisted.
func (s *Store) MigrateInsert(ctx context.Context, fn func(*MigrateTx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning migration transaction: %w", err)
	}
	// Defer FK enforcement so out-of-order/self-referential rows insert cleanly.
	if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys=ON`); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("deferring foreign keys: %w", err)
	}

	if err := fn(&MigrateTx{tx: tx, ctx: ctx}); err != nil {
		_ = tx.Rollback()
		return err
	}

	// Validate foreign keys while still inside the transaction so a violation
	// yields a real rollback rather than a lingering partial commit.
	violations, err := fkCheckTx(ctx, tx)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if len(violations) != 0 {
		_ = tx.Rollback()
		return fmt.Errorf("migration insert has %d foreign-key violation(s): %+v", len(violations), violations)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing migration transaction: %w", err)
	}
	return nil
}

// fkCheckTx runs PRAGMA foreign_key_check against an open transaction.
func fkCheckTx(ctx context.Context, tx *sql.Tx) ([]FKViolation, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return nil, fmt.Errorf("running foreign_key_check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanFKViolations(rows)
}

// InsertQuestRow inserts a quest verbatim.
func (m *MigrateTx) InsertQuestRow(r QuestRow) error {
	_, err := m.tx.ExecContext(m.ctx,
		`INSERT INTO quests
		    (id, workstream, name, description, status, token_budget, tokens_used,
		     parent_quest_id, stack_position, summary, stowed_at, archived_at,
		     created_at, updated_at, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.Workstream, r.Name, r.Description, r.Status,
		r.TokenBudget, r.TokensUsed, r.ParentQuestID, r.StackPosition,
		r.Summary, r.StowedAt, r.ArchivedAt,
		r.CreatedAt, r.UpdatedAt, r.CompletedAt,
	)
	if err != nil {
		return fmt.Errorf("inserting quest %q: %w", r.ID, err)
	}
	return nil
}

// InsertStrandRow inserts a strand verbatim.
func (m *MigrateTx) InsertStrandRow(r StrandRow) error {
	_, err := m.tx.ExecContext(m.ctx,
		`INSERT INTO strands
		    (id, quest_id, name, description, status, token_budget, tokens_used,
		     parent_strand_id, created_at, updated_at, completed_at, archived_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.QuestID, r.Name, r.Description, r.Status,
		r.TokenBudget, r.TokensUsed, r.ParentStrandID,
		r.CreatedAt, r.UpdatedAt, r.CompletedAt, r.ArchivedAt,
	)
	if err != nil {
		return fmt.Errorf("inserting strand %q: %w", r.ID, err)
	}
	return nil
}

// InsertJournalRow inserts a quest_journal entry verbatim.
func (m *MigrateTx) InsertJournalRow(r JournalRow) error {
	_, err := m.tx.ExecContext(m.ctx,
		`INSERT INTO quest_journal (id, quest_id, strand_id, event_type, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		r.ID, r.QuestID, r.StrandID, r.EventType, r.PayloadJSON, r.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("inserting quest journal entry %q: %w", r.ID, err)
	}
	return nil
}

// ForeignKeyCheck runs PRAGMA foreign_key_check and returns every violating row.
// An empty result means the database has no foreign-key violations. This is the
// objective post-cutover integrity proof.
func (s *Store) ForeignKeyCheck(ctx context.Context) ([]FKViolation, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return nil, fmt.Errorf("running foreign_key_check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	return scanFKViolations(rows)
}

// scanFKViolations reads the rows returned by PRAGMA foreign_key_check.
func scanFKViolations(rows *sql.Rows) ([]FKViolation, error) {
	var violations []FKViolation
	for rows.Next() {
		var (
			v     FKViolation
			rowID sql.NullInt64
		)
		if err := rows.Scan(&v.Table, &rowID, &v.Parent, &v.FKID); err != nil {
			return nil, fmt.Errorf("scanning foreign_key_check row: %w", err)
		}
		v.RowID = rowID.Int64
		violations = append(violations, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating foreign_key_check rows: %w", err)
	}
	return violations, nil
}

// CountQuests returns the number of rows in the quests table.
func (s *Store) CountQuests(ctx context.Context) (int, error) {
	return s.count(ctx, "quests")
}

// CountStrands returns the number of rows in the strands table.
func (s *Store) CountStrands(ctx context.Context) (int, error) {
	return s.count(ctx, "strands")
}

// CountJournal returns the number of rows in the quest_journal table.
func (s *Store) CountJournal(ctx context.Context) (int, error) {
	return s.count(ctx, "quest_journal")
}

// count returns the row count of one of the fixed quest tables. table is an
// internal literal (never caller-supplied), so it is safe to interpolate.
func (s *Store) count(ctx context.Context, table string) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting %s: %w", table, err)
	}
	return n, nil
}
