package sqlite

import (
	"context"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// TestFixedPrecisionTimestamp_LexicalMatchesChronological proves the core of the
// fix: the canonical fixed-width format sorts lexically in chronological order
// for a whole-second and a same-second sub-second instant, whereas the legacy
// time.RFC3339Nano format sorts the SAME pair BACKWARDS.
func TestFixedPrecisionTimestamp_LexicalMatchesChronological(t *testing.T) {
	whole := time.Date(2026, 1, 1, 0, 0, 5, 0, time.UTC) // ...:05.000000000 (earlier)
	sub := whole.Add(500 * time.Millisecond)             // ...:05.500000000 (later, same second)

	fixedWhole := formatTime(whole)
	fixedSub := formatTime(sub)

	if fixedWhole >= fixedSub {
		t.Fatalf("fixed-precision lexical order wrong: whole=%q sub=%q; want whole < sub", fixedWhole, fixedSub)
	}
	if len(fixedWhole) != len(fixedSub) {
		t.Fatalf("fixed-precision is not constant width: %d (%q) vs %d (%q)",
			len(fixedWhole), fixedWhole, len(fixedSub), fixedSub)
	}
	if got, want := len(fixedWhole), len("2006-01-02T15:04:05.000000000Z"); got != want {
		t.Fatalf("unexpected fixed-precision width %d (%q), want %d", got, fixedWhole, want)
	}

	// Document the defect the fix eliminates: under RFC3339Nano the later
	// sub-second stamp sorts BEFORE the earlier whole-second stamp, because the
	// whole-second stamp has no fractional part and '.'(0x2E) < 'Z'(0x5A).
	legacyWhole := whole.UTC().Format(time.RFC3339Nano)
	legacySub := sub.UTC().Format(time.RFC3339Nano)
	if legacySub >= legacyWhole {
		t.Fatalf("expected legacy RFC3339Nano to mis-sort (sub before whole): whole=%q sub=%q", legacyWhole, legacySub)
	}
}

// TestWorkLogs_WholeAndSubSecondSortByStringAlone is the acceptance-criteria
// behavioral test: a whole-second and a same-second sub-second audit stamp sort
// correctly under a raw `ORDER BY created_at ASC` — WITHOUT any rowid tiebreak.
//
// The rows are inserted in REVERSE chronological order (the later sub-second row
// first), so insertion order (rowid) does NOT coincidentally produce the correct
// result: only the timestamp string can. This fails under the old variable-width
// format and passes under the fixed-width format.
func TestWorkLogs_WholeAndSubSecondSortByStringAlone(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	whole := time.Date(2026, 3, 4, 12, 30, 5, 0, time.UTC) // earlier (whole second)
	sub := whole.Add(500 * time.Millisecond)               // later (same second)

	// Insert LATER first, EARLIER second, so rowid order is the inverse of time.
	if _, err := store.CreateWorkLog(ctx, model.CreateWorkLog{
		AgentName: "agent", EventType: model.WorkLogEventProgress,
		Summary: "later-subsecond", CreatedAt: &sub,
	}); err != nil {
		t.Fatalf("CreateWorkLog(sub): %v", err)
	}
	if _, err := store.CreateWorkLog(ctx, model.CreateWorkLog{
		AgentName: "agent", EventType: model.WorkLogEventProgress,
		Summary: "earlier-wholesecond", CreatedAt: &whole,
	}); err != nil {
		t.Fatalf("CreateWorkLog(whole): %v", err)
	}

	// Raw query with NO rowid tiebreak — proves the timestamp string alone sorts
	// chronologically.
	rows, err := store.DB().QueryContext(ctx,
		`SELECT summary FROM work_logs ORDER BY created_at ASC`)
	if err != nil {
		t.Fatalf("raw query: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var order []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		order = append(order, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows.Err: %v", err)
	}

	want := []string{"earlier-wholesecond", "later-subsecond"}
	if len(order) != len(want) || order[0] != want[0] || order[1] != want[1] {
		t.Fatalf("ORDER BY created_at ASC (no tiebreak) = %v, want %v", order, want)
	}
}
