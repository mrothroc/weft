package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func seedDispatchTaskOwner(t *testing.T, s *SQLiteStore, task string) {
	t.Helper()
	_, err := s.db.Exec(`INSERT INTO dispatch_lifecycle_handles(authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at) VALUES('authority','scope','key',1,'claim','private-handle','{}','digest','run','namespace',?,1,'open','2026-01-01T00:00:00.000000000Z')`, task)
	if err != nil {
		t.Fatal(err)
	}
}
func TestDispatchTaskDeleteGuardBeforeChildren(t *testing.T) {
	for _, hold := range []string{"owner", "reserved", "bound", "transferred"} {
		for _, route := range []string{"root", "transaction", "project", "raw_cascade"} {
			t.Run(hold+"/"+route, func(t *testing.T) {
				s := newTestStore(t)
				task := sessionTask(t, s)
				sibling, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: task.ProjectID, Title: "dependency"})
				if err != nil {
					t.Fatal(err)
				}
				dep, err := s.CreateTaskDependency(t.Context(), model.CreateTaskDependency{TaskID: task.ID, DependsOnTaskID: sibling.ID})
				if err != nil {
					t.Fatal(err)
				}
				if hold == "owner" {
					seedDispatchTaskOwner(t, s, task.ID)
				} else {
					seedDispatchReservation(t, s, task.ID, s.projectRoot, "owned", hold)
				}
				if route == "root" || route == "transaction" {
					// Supported deletion guards run before child writes; the
					// later task trigger must not mask a missing early guard.
					if _, e := s.db.Exec(`CREATE TRIGGER dependency_delete_tripwire BEFORE DELETE ON task_dependencies BEGIN SELECT RAISE(ABORT,'dependency_delete_tripwire'); END`); e != nil {
						t.Fatal(e)
					}
				}
				switch route {
				case "root":
					err = s.DeleteTask(t.Context(), task.ID)
				case "project":
					err = s.DeleteProject(t.Context(), task.ProjectID)
				case "raw_cascade":
					_, err = s.db.Exec(`DELETE FROM projects WHERE id=?`, task.ProjectID)
				case "transaction":
					txErr := s.WithTx(t.Context(), func(tx storage.Store) error {
						err = tx.DeleteTask(t.Context(), task.ID)
						// A caller may intentionally recover from a refused operation and commit.
						_, e := getTaskDependency(t.Context(), tx.(*txStore).tx, dep.ID)
						if e != nil {
							t.Errorf("refused tx deleted child before ownership check: %v", e)
						}
						return nil
					})
					if txErr != nil {
						t.Fatal(txErr)
					}
				}
				if route == "raw_cascade" {
					if err == nil || !strings.Contains(err.Error(), "dispatch_lifecycle_busy") {
						t.Fatalf("raw parent bypassed trigger: %v", err)
					}
				} else if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("delete did not return typed conflict: %v", err)
				}
				if _, e := s.GetTask(t.Context(), task.ID); e != nil {
					t.Fatalf("refused delete lost task: %v", e)
				}
				if _, e := getTaskDependency(t.Context(), s.db, dep.ID); e != nil {
					t.Fatalf("refused delete lost dependency: %v", e)
				}
			})
		}
	}
}
func TestDispatchReservationRepairPreservesOwnership(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	owned := seedDispatchReservation(t, s, task.ID, s.projectRoot, "reserved", "reserved")
	newer := sessionBegin(t, s, task.ID, "manual")
	if _, err := s.db.Exec(`UPDATE work_sessions SET execution_source='daemon.redispatch' WHERE id=?`, newer.ID); err != nil {
		t.Fatal(err)
	}
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = repairLegacyDispatchSessions(tx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	current, err := s.GetWorkSession(t.Context(), owned.ID)
	if err != nil || current.Status != model.WorkSessionStatusActive {
		t.Fatalf("repair stole reserved session: %v", err)
	}
}

func TestDispatchDeleteRetainsSettledHistory(t *testing.T) {
	for _, state := range []string{"released", "abandoned", "transferred"} {
		t.Run(state, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			ws := seedDispatchReservation(t, s, task.ID, s.projectRoot, "historical", "reserved")
			var run, effect any
			if state != "released" {
				run = "original-run"
			}
			if state == "abandoned" {
				effect = "original-abandon"
			}
			if _, err := s.db.Exec(`UPDATE dispatch_session_reservations SET state=?,run_id=?,abandon_effect_id=? WHERE preparation_id='historical'`, state, run, effect); err != nil {
				t.Fatal(err)
			}
			if _, err := s.EndWorkSession(t.Context(), ws.ID, model.EndWorkSession{Status: model.WorkSessionStatusAbandoned}); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteTask(t.Context(), task.ID); err != nil {
				t.Fatal(err)
			}
			var persisted string
			if err := s.db.QueryRow(`SELECT state FROM dispatch_session_reservations WHERE preparation_id='historical'`).Scan(&persisted); err != nil || persisted != state {
				t.Fatalf("task deletion lost tombstone: %v", err)
			}
		})
	}
}

func TestDispatchReservationPreventsWorktreePrune(t *testing.T) {
	for _, state := range []string{"reserved", "bound"} {
		t.Run(state, func(t *testing.T) {
			s, record, now := pruneQueueFixture(t)
			seedDispatchReservation(t, s, record.TaskID, record.SourceRoot, "preliminary", state)
			removedCalls := 0
			reason, removed, err := PruneWorktree(t.Context(), s, record, record.SourceRoot, now, func(context.Context) (bool, error) { return true, nil }, func(context.Context) error { removedCalls++; return nil })
			if err != nil || removed || removedCalls != 0 || reason != "dispatch-reservation" {
				t.Fatalf("prune bypassed reservation: reason=%s removed=%v calls=%d err=%v", reason, removed, removedCalls, err)
			}
		})
	}
}
