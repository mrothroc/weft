package poolstore

import (
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func inboxLookupStore(t testing.TB) *Store {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	inbox, err := escalation.OpenInbox(t.Context(), filepath.Join(root, ".weft", "daemon.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	if err = inbox.Close(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestDecisionInboxReceiptLookup(t *testing.T) {
	s := inboxLookupStore(t)
	ctx := t.Context()
	const insert = `INSERT INTO decision_inbox(id,task_id,question,metadata_json,created_at,resolved_at)
VALUES(?,?,'question','{"weft_local_pause_id":"pause"}','2026-01-01T00:00:00.000000000Z','2026-01-02T00:00:00.000000000Z')`
	if _, err := s.db.Exec(insert, "a", "task"); err != nil {
		t.Fatal(err)
	}
	if id, err := s.EscalationForPause(ctx, "task", "pause"); err != nil || id != "a" {
		t.Fatalf("resolved: %q %v", id, err)
	}
	if _, err := s.EscalationForPause(ctx, "other", "pause"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("foreign: %v", err)
	}
	if _, err := s.EscalationForPause(ctx, "task", "missing"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.db.Exec("UPDATE escalation_owner_control SET phase='maintenance'"); err != nil {
		t.Fatal(err)
	}
	var maintenance *sqliteguard.MaintenanceError
	if id, err := s.EscalationForPause(ctx, "task", "pause"); id != "" || !errors.As(err, &maintenance) {
		t.Fatalf("fence: %q %v", id, err)
	}
	if _, err := s.db.Exec("UPDATE escalation_owner_control SET phase='legacy'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(insert, "b", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EscalationForPause(ctx, "task", "pause"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("duplicate: %v", err)
	}
}

func BenchmarkEscalationForPause(b *testing.B) {
	s := inboxLookupStore(b)
	_, err := s.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<25000)
INSERT INTO decision_inbox(id,task_id,question,options_json,metadata_json,created_at,resolved_at)
SELECT 'id-'||i,'task','Choose an option','["go","wait"]',json_object('weft_local_pause_id','pause-'||i),
'2026-01-01T00:00:00.000000000Z','2026-01-02T00:00:00.000000000Z' FROM n`)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		id, err := s.EscalationForPause(b.Context(), "task", "pause-25000")
		if err != nil || id != "id-25000" {
			b.Fatalf("%s: %v", id, err)
		}
	}
}
