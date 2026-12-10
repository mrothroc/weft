package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestReceiptTwoRootCascadeAndSuccessorIsolation(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		name := "forward"
		if reverse {
			name = "reverse"
		}
		t.Run(name, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			p, s := journalAppProvider(t, root)
			receiptExec(t, s.DB(), "UPDATE tasks SET status='escalated' WHERE id='task'")
			aRoot, bRoot := root, t.TempDir()
			if reverse {
				aRoot, bRoot = bRoot, aRoot
			}
			a := newReceiptCandidate(t, p, aRoot, "a")
			b := newReceiptCandidate(t, p, bRoot, "b")
			expected := b.grant
			expected.State = "bound"
			run := b.open.Binding.RunID
			expected.RunID = &run
			before, err := json.Marshal(expected)
			if err != nil {
				t.Fatal(err)
			}
			a.apply(t, "reopen")
			if _, err = b.backend.Apply(t.Context(), b.command(t, "reopen")); err == nil {
				t.Fatal("second root stole task owner")
			}
			// Public forced lifecycle and deletion routes must respect exact ownership.
			for _, operation := range []struct {
				method string
				args   any
			}{
				{"update", map[string]any{"task_id": "task", "status": "cancelled", "force": true}},
				{"delete", map[string]any{"task_id": "task"}},
			} {
				if err = receiptToolCall(p, t, "tasks", operation.method, operation.args); !strings.HasPrefix(journalRule(err), "CONFLICT/") {
					t.Fatalf("public %s lost typed task-owner refusal: %s", operation.method, journalRule(err))
				}
			}
			a.apply(t, "seal_rejected")
			a.apply(t, "restore")
			receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 2)
			receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_session_reservations WHERE state='bound'", 2)
			receiptCount(t, s.DB(), "SELECT count(*) FROM task_status_log WHERE from_status='in_progress' AND to_status='escalated'", 1)
			replay, err := b.backend.Reserve(t.Context(), b.reserve)
			if err != nil {
				t.Fatal(err)
			}
			after, err := json.Marshal(replay)
			if err != nil {
				t.Fatal(err)
			}
			// Binding adds the original run ID; every original ownership field survives.
			if string(before) != string(after) {
				t.Fatal("restore changed another root's ownership")
			}
			b.apply(t, "reopen")
			bBefore, err := json.Marshal(b.read(t))
			if err != nil {
				t.Fatal(err)
			}
			a.apply(t, "abandon")
			bAfter, err := json.Marshal(b.read(t))
			if err != nil || string(bBefore) != string(bAfter) {
				t.Fatal("predecessor cleanup overwrote successor")
			}
			receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_handles WHERE owns_task=1 AND run_id=?", 1, b.open.Binding.RunID)
			receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE id=? AND status='active'", 1, b.grant.SessionID)
			// A's retired slot really is reusable while B still owns its separate root.
			next := newReceiptCandidate(t, p, aRoot, "next")
			if next.grant.SessionID == a.grant.SessionID {
				t.Fatal("successor reused abandoned session")
			}
			b.apply(t, "seal_rejected")
			b.apply(t, "restore")
			b.apply(t, "abandon")
			next.apply(t, "seal_rejected")
			next.apply(t, "abandon")
			if err = receiptToolCall(p, t, "tasks", "update", map[string]any{"task_id": "task", "status": "cancelled", "force": true}); err != nil {
				t.Fatalf("settled ownership blocked ordinary transition: %v", err)
			}
		})
	}
}

func TestReceiptProviderTransactionAbortMatrix(t *testing.T) {
	for _, boundary := range []string{"reopen_receipt", "restore_receipt", "abandon_after_retirement", "abandon_after_end", "abandon_after_receipt"} {
		t.Run(boundary, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			p, s := journalAppProvider(t, root)
			receiptExec(t, s.DB(), "UPDATE tasks SET status='escalated' WHERE id='task'")
			c := newReceiptCandidate(t, p, root, "abort")
			kind := "reopen"
			if boundary != "reopen_receipt" {
				c.apply(t, "reopen")
				c.apply(t, "seal_rejected")
				kind = "restore"
			}
			if boundary != "reopen_receipt" && boundary != "restore_receipt" {
				c.apply(t, "restore")
				kind = "abandon"
			}
			before := receiptProviderSnapshot(t, s.DB(), c.open.Binding.RunID)
			var owners, audits int
			if err := s.DB().QueryRow("SELECT (SELECT count(*) FROM dispatch_lifecycle_handles WHERE owns_task=1),(SELECT count(*) FROM task_status_log)").Scan(&owners, &audits); err != nil {
				t.Fatal(err)
			}

			snapshot, err := json.Marshal(c.read(t))
			if err != nil {
				t.Fatal(err)
			}
			trigger := `CREATE TRIGGER abort_effect BEFORE INSERT ON dispatch_lifecycle_receipts BEGIN SELECT RAISE(ABORT,'injected receipt abort'); END`
			if boundary == "abandon_after_retirement" {
				trigger = `CREATE TRIGGER abort_effect BEFORE UPDATE OF status ON work_sessions BEGIN SELECT RAISE(ABORT,'injected session abort'); END`
			}
			if boundary == "abandon_after_receipt" {
				trigger = `CREATE TRIGGER abort_effect BEFORE UPDATE OF phase ON dispatch_lifecycle_handles WHEN NEW.phase='rejected' BEGIN SELECT RAISE(ABORT,'injected phase abort'); END`
			}
			receiptExec(t, s.DB(), trigger)
			if _, err = c.backend.Apply(t.Context(), c.command(t, kind)); err == nil {
				t.Fatal("injected transaction boundary committed")
			}
			receiptExec(t, s.DB(), "DROP TRIGGER abort_effect")
			receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_handles WHERE owns_task=1", owners)
			receiptCount(t, s.DB(), "SELECT count(*) FROM task_status_log", audits)

			if after := receiptProviderSnapshot(t, s.DB(), c.open.Binding.RunID); after != before {
				t.Fatalf("aborted effect changed domain: before=%+v after=%+v", before, after)
			}
			current, err := json.Marshal(c.read(t))
			if err != nil || string(current) != string(snapshot) {
				t.Fatal("aborted transaction retained receipt or owner change")
			}
			c.apply(t, kind)
			receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind=?", 1, kind)
		})
	}
}
