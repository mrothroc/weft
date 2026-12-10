package sqlite

import (
	"testing"
)

func TestCompetingDispatchTaskHolds(t *testing.T) {
	type seed func(*testing.T, *SQLiteStore, string, dispatchAuthority)
	exec := func(t *testing.T, s *SQLiteStore, query string, args ...any) {
		t.Helper()
		if _, err := s.db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	queue := func(status string, attempt int, admission bool, run string) seed {
		return func(t *testing.T, s *SQLiteStore, task string, _ dispatchAuthority) {
			if admission {
				exec(t, s, `INSERT INTO task_queue(id,task_id,task_spec,status,run_attempt,admission_key,admission_digest,run_id,dispatched_at,placement) VALUES(?,?,'{}',?,?,?,'digest',?,'2026-01-01T00:00:00.000000000Z','pool')`, run, task, status, attempt, "key-"+run, run)
			} else {
				exec(t, s, `INSERT INTO task_queue(id,task_id,task_spec,status,run_attempt) VALUES(?,?,'{}',?,?)`, run, task, status, attempt)
			}
		}
	}
	guard := func(t *testing.T, s *SQLiteStore, task string, _ dispatchAuthority) {
		exec(t, s, `INSERT INTO adhoc_task_guards(task_id,binding_id,reservation_id,authority_id,authority_locator,run_id,attempt,lease_token,lease_generation,actor_id,source_root,request_digest,phase,receipt) VALUES(?,'binding','reservation','authority','locator','run',1,'token','generation','actor','root','digest','active','{}')`, task)
	}
	completion := func(t *testing.T, s *SQLiteStore, task string, _ dispatchAuthority) {
		exec(t, s, `INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root) VALUES(?,'locker','queue',1,'root')`, task)
	}
	locked := func(t *testing.T, s *SQLiteStore, task string, _ dispatchAuthority) {
		exec(t, s, `UPDATE tasks SET locked_by='locker' WHERE id=?`, task)
	}
	handle := func(kind, difference string, held bool) seed {
		return func(t *testing.T, s *SQLiteStore, task string, a dispatchAuthority) {
			if kind != "" {
				a.kind = kind
			}
			switch difference {
			case "authority":
				a.authority = "other-authority"
			case "scope":
				a.scope = "other-scope"
			case "operation":
				a.operation = "other-operation"
			}
			var run, acquisition, claimant, claimedAt any
			owns, phase, holder := 0, "accepted", "none"
			if a.kind == "submission" {
				run = "handle-run"
				if held {
					owns, phase = 1, "open"
				}
			} else {
				acquisition, phase = "claim", "settled"
				if held {
					phase, holder, claimant, claimedAt = "active", "interactive", "claimant", "2026-01-01T00:00:00.000000000Z"
				}
			}
			exec(t, s, `INSERT INTO dispatch_lifecycle_handles(authority_kind,authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at,acquisition_id,holder_kind,claimant,claimed_at) VALUES(?,?,?,?,1,'claim','handle','{}','digest',?,'namespace',?,?,?,'2026-01-01T00:00:00.000000000Z',?,?,?,?)`, a.kind, a.authority, a.scope, a.operation, run, task, owns, phase, acquisition, holder, claimant, claimedAt)
		}
	}
	reservation := func(state string, active bool, pending string) seed {
		return func(t *testing.T, s *SQLiteStore, task string, a dispatchAuthority) {
			ws := seedDispatchReservation(t, s, task, s.projectRoot, "reservation", state)
			if !active {
				exec(t, s, `UPDATE work_sessions SET status='abandoned' WHERE id=?`, ws.ID)
			}
			if pending != "" {
				attempt := 0
				if pending == "retry" {
					attempt = 1
				}
				queue("pending", attempt, true, "run-reservation")(t, s, task, a)
			}
		}
	}
	type testCase struct {
		name                  string
		seed                  seed
		submission, execution int
	}
	cases := []testCase{
		{"empty", nil, 0, 0},
		{"queue_pending_legacy", queue("pending", 0, false, "queue"), 1, 1},
		{"queue_unacquired_intent", queue("pending", 0, true, "queue"), 1, 0},
		{"queue_pending_retry", queue("pending", 1, true, "queue"), 1, 1},
		{"queue_leased", queue("leased", 0, true, "queue"), 1, 1},
		{"queue_completed", queue("completed", 1, true, "queue"), 0, 0},
		{"queue_failed", queue("failed", 1, true, "queue"), 0, 0},
		{"adhoc_guard", guard, 1, 1},
		{"completion_lock", completion, 1, 1},
		{"task_locked_by", locked, 1, 1},
		{"own_handle", handle("", "", true), 0, 0},
		{"handle_other_authority", handle("", "authority", true), 1, 1},
		{"handle_other_scope", handle("", "scope", true), 1, 1},
		{"handle_other_operation", handle("", "operation", true), 1, 1},
		{"submission_handle", handle("submission", "authority", true), 1, 1},
		{"execution_handle", handle("task_execution", "authority", true), 1, 1},
		{"retained_submission_handle", handle("submission", "authority", false), 0, 0},
		{"retained_execution_handle", handle("task_execution", "authority", false), 0, 0},
		{"reservation_reserved", reservation("reserved", true, ""), 0, 1},
		{"reservation_bound", reservation("bound", true, ""), 0, 1},
		{"reservation_transferred_active", reservation("transferred", true, ""), 0, 1},
		{"reservation_transferred_inactive", reservation("transferred", false, ""), 0, 0},
		{"reservation_transferred_unacquired", reservation("transferred", true, "intent"), 1, 0},
		{"reservation_transferred_retry", reservation("transferred", true, "retry"), 1, 2},
	}
	all := func(t *testing.T, s *SQLiteStore, task string, a dispatchAuthority) {
		for _, seed := range []seed{reservation("reserved", true, ""), queue("pending", 1, true, "queue"), guard, completion, locked, handle("submission", "authority", true)} {
			seed(t, s, task, a)
		}
	}
	cases = append(cases, testCase{"all_sources", all, 5, 6})
	cases = append(cases, testCase{"other_task", func(t *testing.T, s *SQLiteStore, _ string, a dispatchAuthority) {
		all(t, s, sessionTask(t, s).ID, a)
	}, 0, 0})
	for _, kind := range []string{"submission", "task_execution"} {
		for _, tc := range cases {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				s := newTestStore(t)
				task := sessionTask(t, s)
				a := dispatchAuthority{kind: kind, authority: "authority", scope: "scope", operation: "operation"}
				if tc.seed != nil {
					tc.seed(t, s, task.ID, a)
				}
				tx, err := s.db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }()
				got, err := competingDispatchTaskHolds(t.Context(), tx, task.ID, a)
				if err != nil {
					t.Fatal(err)
				}
				want := tc.submission
				if kind == "task_execution" {
					want = tc.execution
				}
				if got != want {
					t.Fatalf("competingDispatchTaskHolds() = %d, want %d", got, want)
				}
			})
		}
	}
}
