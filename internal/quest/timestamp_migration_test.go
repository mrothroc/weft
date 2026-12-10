package quest

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func TestMigrateSchema_MixedFormatOrdersChronologically(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "quest.db")
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const questID = "historical-quest"
	parentCreatedAt := timefmt.Format(time.Date(2026, 7, 26, 22, 0, 0, 0, time.UTC))
	if _, err := store.db.Exec(
		`INSERT INTO quests (id, workstream, name, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		questID, "main", "Historical quest", string(QuestStatusActive),
		parentCreatedAt, parentCreatedAt,
	); err != nil {
		t.Fatalf("insert parent quest: %v", err)
	}

	historicalRows := []struct {
		id        string
		createdAt string
	}{
		{id: "whole-second", createdAt: "2026-07-26T22:30:00Z"},
		{id: "prefix-short", createdAt: "2026-07-26T22:30:00.1Z"},
		{id: "prefix-long", createdAt: "2026-07-26T22:30:00.12Z"},
		{id: "nine-digits", createdAt: "2026-07-26T22:30:00.123456789Z"},
	}
	if historicalRows[1].createdAt < historicalRows[2].createdAt {
		t.Fatal("test fixture no longer demonstrates RFC3339Nano lexical inversion")
	}

	originalInstants := make(map[string]time.Time, len(historicalRows))
	for _, row := range historicalRows {
		parsed, err := timefmt.Parse(row.createdAt)
		if err != nil {
			t.Fatalf("parse fixture %q: %v", row.createdAt, err)
		}
		originalInstants[row.id] = parsed
		if _, err := store.db.Exec(
			`INSERT INTO quest_journal
			    (id, quest_id, event_type, payload_json, created_at)
			 VALUES (?, ?, ?, ?, ?)`,
			row.id, questID, JournalEventProbeEmitted, "{}", row.createdAt,
		); err != nil {
			t.Fatalf("insert journal row %q: %v", row.id, err)
		}
	}

	if _, err := store.db.Exec(
		`UPDATE _quest_meta SET value = '1' WHERE key = 'schema_version'`,
	); err != nil {
		t.Fatalf("reset schema version: %v", err)
	}
	if err := migrateSchema(context.Background(), store.db); err != nil {
		t.Fatalf("migrateSchema: %v", err)
	}

	stored := readJournalCreatedAtValues(t, store, questID)
	for id, value := range stored {
		parsed, err := timefmt.Parse(value)
		if err != nil {
			t.Fatalf("parse normalized created_at for %q (%q): %v", id, value, err)
		}
		if want := timefmt.Format(parsed); value != want {
			t.Errorf("created_at for %q = %q, want fixed-width %q", id, value, want)
		}
		if !parsed.Equal(originalInstants[id]) {
			t.Errorf("created_at instant for %q changed: got %v, want %v",
				id, parsed, originalInstants[id])
		}
	}

	entries, err := store.ListJournalByQuest(context.Background(), questID)
	if err != nil {
		t.Fatalf("ListJournalByQuest: %v", err)
	}
	if len(entries) != len(historicalRows) {
		t.Fatalf("ListJournalByQuest returned %d rows, want %d",
			len(entries), len(historicalRows))
	}
	positions := make(map[string]int, len(entries))
	for i, entry := range entries {
		positions[entry.ID] = i
		if i > 0 && entry.CreatedAt.Before(entries[i-1].CreatedAt) {
			t.Errorf("rows out of chronological order at %d: %v before %v",
				i, entry.CreatedAt, entries[i-1].CreatedAt)
		}
	}
	if positions["prefix-short"] >= positions["prefix-long"] {
		t.Errorf(".1Z row position = %d, want before .12Z row at %d",
			positions["prefix-short"], positions["prefix-long"])
	}

	if got := readQuestSchemaVersion(t, store); got != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema_version = %q, want %d", got, SchemaVersion)
	}

	var changesBefore int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesBefore); err != nil {
		t.Fatalf("read total_changes before second migration: %v", err)
	}
	if err := migrateSchema(context.Background(), store.db); err != nil {
		t.Fatalf("second migrateSchema: %v", err)
	}
	var changesAfter int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesAfter); err != nil {
		t.Fatalf("read total_changes after second migration: %v", err)
	}
	if changesAfter != changesBefore {
		t.Errorf("second migration changed rows: total_changes %d -> %d",
			changesBefore, changesAfter)
	}
	storedAgain := readJournalCreatedAtValues(t, store, questID)
	for id, value := range stored {
		if storedAgain[id] != value {
			t.Errorf("created_at for %q changed on second migration: %q -> %q",
				id, value, storedAgain[id])
		}
	}
}

func TestMigrateSchema_FreshDBIsVersion2AndNoop(t *testing.T) {
	store := newTestStore(t)
	if got := readQuestSchemaVersion(t, store); got != strconv.Itoa(SchemaVersion) {
		t.Fatalf("fresh schema_version = %q, want %d", got, SchemaVersion)
	}

	var changesBefore int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesBefore); err != nil {
		t.Fatalf("read total_changes before migration: %v", err)
	}
	if err := migrateSchema(context.Background(), store.db); err != nil {
		t.Fatalf("migrateSchema: %v", err)
	}
	var changesAfter int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesAfter); err != nil {
		t.Fatalf("read total_changes after migration: %v", err)
	}
	if changesAfter != changesBefore {
		t.Errorf("fresh-db migration changed rows: total_changes %d -> %d",
			changesBefore, changesAfter)
	}
}

func readJournalCreatedAtValues(t *testing.T, store *Store, questID string) map[string]string {
	t.Helper()

	rows, err := store.db.Query(
		`SELECT id, created_at FROM quest_journal WHERE quest_id = ?`, questID,
	)
	if err != nil {
		t.Fatalf("query journal timestamps: %v", err)
	}
	defer func() { _ = rows.Close() }()

	values := make(map[string]string)
	for rows.Next() {
		var id, createdAt string
		if err := rows.Scan(&id, &createdAt); err != nil {
			t.Fatalf("scan journal timestamp: %v", err)
		}
		values[id] = createdAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate journal timestamps: %v", err)
	}
	return values
}

func readQuestSchemaVersion(t *testing.T, store *Store) string {
	t.Helper()

	var version string
	if err := store.db.QueryRow(
		`SELECT value FROM _quest_meta WHERE key = 'schema_version'`,
	).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	return version
}
