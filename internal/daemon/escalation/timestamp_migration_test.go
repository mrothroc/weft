package escalation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func TestNormalizeTimestamps_MixedFormatTableOrdersChronologically(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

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
			`INSERT INTO decision_inbox (id, task_id, question, created_at) VALUES (?, ?, ?, ?)`,
			row.id, "task-"+row.id, "Historical question?", row.createdAt,
		); err != nil {
			t.Fatalf("insert %q: %v", row.id, err)
		}
	}
	if _, err := store.db.Exec(
		`DELETE FROM _decision_inbox_meta WHERE key = 'timestamps_normalized'`,
	); err != nil {
		t.Fatalf("clear normalization flag: %v", err)
	}

	if err := normalizeTimestampsContext(context.Background(), store.db); err != nil {
		t.Fatalf("normalizeTimestamps: %v", err)
	}

	stored := readCreatedAtValues(t, store)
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

	escalations, err := store.ListAllEscalations(context.Background())
	if err != nil {
		t.Fatalf("ListAllEscalations: %v", err)
	}
	if len(escalations) != len(historicalRows) {
		t.Fatalf("ListAllEscalations returned %d rows, want %d",
			len(escalations), len(historicalRows))
	}
	positions := make(map[string]int, len(escalations))
	for i, escalation := range escalations {
		positions[escalation.ID] = i
		if i > 0 && escalation.CreatedAt.Before(escalations[i-1].CreatedAt) {
			t.Errorf("rows out of chronological order at %d: %v before %v",
				i, escalation.CreatedAt, escalations[i-1].CreatedAt)
		}
	}
	if positions["prefix-short"] >= positions["prefix-long"] {
		t.Errorf(".1Z row position = %d, want before .12Z row at %d",
			positions["prefix-short"], positions["prefix-long"])
	}

	var changesBefore int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesBefore); err != nil {
		t.Fatalf("read total_changes before second normalization: %v", err)
	}
	if err := normalizeTimestampsContext(context.Background(), store.db); err != nil {
		t.Fatalf("second normalizeTimestamps: %v", err)
	}
	var changesAfter int64
	if err := store.db.QueryRow(`SELECT total_changes()`).Scan(&changesAfter); err != nil {
		t.Fatalf("read total_changes after second normalization: %v", err)
	}
	if changesAfter != changesBefore {
		t.Errorf("second normalization changed rows: total_changes %d -> %d",
			changesBefore, changesAfter)
	}
	storedAgain := readCreatedAtValues(t, store)
	if len(storedAgain) != len(stored) {
		t.Fatalf("second normalization returned %d stored values, want %d",
			len(storedAgain), len(stored))
	}
	for id, value := range stored {
		if storedAgain[id] != value {
			t.Errorf("created_at for %q changed on second normalization: %q -> %q",
				id, value, storedAgain[id])
		}
	}
}

func TestNormalizeTimestamps_SkipsUnparseable(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(dbPath)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const garbage = "definitely-not-a-timestamp"
	if _, err := store.db.Exec(
		`INSERT INTO decision_inbox (id, task_id, question, created_at) VALUES (?, ?, ?, ?)`,
		"bad-created-at", "task-bad-created-at", "Bad timestamp?", garbage,
	); err != nil {
		t.Fatalf("insert garbage timestamp: %v", err)
	}
	if _, err := store.db.Exec(
		`DELETE FROM _decision_inbox_meta WHERE key = 'timestamps_normalized'`,
	); err != nil {
		t.Fatalf("clear normalization flag: %v", err)
	}

	if err := normalizeTimestampsContext(context.Background(), store.db); err != nil {
		t.Fatalf("normalizeTimestamps: %v", err)
	}

	var stored string
	if err := store.db.QueryRow(
		`SELECT created_at FROM decision_inbox WHERE id = 'bad-created-at'`,
	).Scan(&stored); err != nil {
		t.Fatalf("read garbage timestamp: %v", err)
	}
	if stored != garbage {
		t.Errorf("unparseable created_at = %q, want unchanged %q", stored, garbage)
	}

	var flag string
	if err := store.db.QueryRow(
		`SELECT value FROM _decision_inbox_meta WHERE key = 'timestamps_normalized'`,
	).Scan(&flag); err != nil {
		t.Fatalf("read normalization flag: %v", err)
	}
	if flag != "1" {
		t.Errorf("normalization flag = %q, want 1", flag)
	}
}

func readCreatedAtValues(t *testing.T, store *Store) map[string]string {
	t.Helper()

	rows, err := store.db.Query(`SELECT id, created_at FROM decision_inbox`)
	if err != nil {
		t.Fatalf("query created_at values: %v", err)
	}
	defer func() { _ = rows.Close() }()

	values := make(map[string]string)
	for rows.Next() {
		var id, createdAt string
		if err := rows.Scan(&id, &createdAt); err != nil {
			t.Fatalf("scan created_at value: %v", err)
		}
		values[id] = createdAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate created_at values: %v", err)
	}
	return values
}
