package quest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
)

// MigrationRows is the complete projection shared by historic import and replay.
type MigrationRows struct {
	Quests  []QuestRow
	Strands []StrandRow
	Journal []JournalRow
}

type migrationRowReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ReadMigrationRows reads all three tables in deterministic order.
func ReadMigrationRows(ctx context.Context, q migrationRowReader) (MigrationRows, error) {
	var rows MigrationRows
	if err := readMigrationQuests(ctx, q, &rows); err != nil {
		return rows, err
	}
	if err := readMigrationStrands(ctx, q, &rows); err != nil {
		return rows, err
	}
	if err := readMigrationJournal(ctx, q, &rows); err != nil {
		return rows, err
	}
	return rows, nil
}

// ErrDifferentMigrationRows identifies a populated destination that cannot replay.
var ErrDifferentMigrationRows = errors.New("destination quest.db contains different or additional rows")

// ReplayMigration observes and inserts within the same deferred-FK transaction.
func (s *Store) ReplayMigration(ctx context.Context, expected MigrationRows) (replayed bool, err error) {
	err = s.MigrateInsert(ctx, func(tx *MigrateTx) error {
		actual, err := ReadMigrationRows(ctx, tx.tx)
		if err != nil {
			return err
		}
		if len(actual.Quests)+len(actual.Strands)+len(actual.Journal) == 0 {
			return tx.InsertMigrationRows(expected)
		}
		if !slices.Equal(actual.Quests, expected.Quests) || !slices.Equal(actual.Strands, expected.Strands) || !slices.Equal(actual.Journal, expected.Journal) {
			return ErrDifferentMigrationRows
		}
		replayed = true
		return nil
	})
	return replayed, err
}

func (m *MigrateTx) InsertMigrationRows(rows MigrationRows) error {
	for _, row := range rows.Quests {
		if err := m.InsertQuestRow(row); err != nil {
			return err
		}
	}
	for _, row := range rows.Strands {
		if err := m.InsertStrandRow(row); err != nil {
			return err
		}
	}
	for _, row := range rows.Journal {
		if err := m.InsertJournalRow(row); err != nil {
			return err
		}
	}
	return nil
}

func readMigrationQuests(ctx context.Context, db migrationRowReader, rowsOut *MigrationRows) error {
	// description and summary are DEFAULT '' columns the quest.db read path treats
	// as non-nullable; coalesce a legacy NULL to '' so the copy round-trips.
	rows, err := db.QueryContext(ctx, `SELECT
	    id, workstream, name, COALESCE(description, ''), status, token_budget, tokens_used,
	    parent_quest_id, stack_position, COALESCE(summary, ''), stowed_at, archived_at,
	    created_at, updated_at, completed_at
	 FROM quests ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return fmt.Errorf("cutover: reading quests: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var r QuestRow
		if err := rows.Scan(
			&r.ID, &r.Workstream, &r.Name, &r.Description, &r.Status,
			&r.TokenBudget, &r.TokensUsed, &r.ParentQuestID, &r.StackPosition,
			&r.Summary, &r.StowedAt, &r.ArchivedAt,
			&r.CreatedAt, &r.UpdatedAt, &r.CompletedAt,
		); err != nil {
			return fmt.Errorf("cutover: scanning quest: %w", err)
		}
		rowsOut.Quests = append(rowsOut.Quests, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("cutover: iterating quests: %w", err)
	}
	return nil
}

func readMigrationStrands(ctx context.Context, db migrationRowReader, rowsOut *MigrationRows) error {
	rows, err := db.QueryContext(ctx, `SELECT
	    id, quest_id, name, COALESCE(description, ''), status, token_budget, tokens_used,
	    parent_strand_id, created_at, updated_at, completed_at, archived_at
	 FROM strands ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return fmt.Errorf("cutover: reading strands: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var r StrandRow
		if err := rows.Scan(
			&r.ID, &r.QuestID, &r.Name, &r.Description, &r.Status,
			&r.TokenBudget, &r.TokensUsed, &r.ParentStrandID,
			&r.CreatedAt, &r.UpdatedAt, &r.CompletedAt, &r.ArchivedAt,
		); err != nil {
			return fmt.Errorf("cutover: scanning strand: %w", err)
		}
		rowsOut.Strands = append(rowsOut.Strands, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("cutover: iterating strands: %w", err)
	}
	return nil
}

func readMigrationJournal(ctx context.Context, db migrationRowReader, rowsOut *MigrationRows) error {
	rows, err := db.QueryContext(ctx, `SELECT
	    id, quest_id, strand_id, event_type, payload_json, created_at
	 FROM quest_journal ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return fmt.Errorf("cutover: reading quest_journal: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var r JournalRow
		if err := rows.Scan(
			&r.ID, &r.QuestID, &r.StrandID, &r.EventType, &r.PayloadJSON, &r.CreatedAt,
		); err != nil {
			return fmt.Errorf("cutover: scanning quest journal entry: %w", err)
		}
		rowsOut.Journal = append(rowsOut.Journal, r)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("cutover: iterating quest_journal: %w", err)
	}
	return nil
}
