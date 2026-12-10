package sqlite

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Exercise the existing competing placement entry points, not a copy of their
// SQL predicates. Holder variants are fixtures for this exclusion contract;
// public interactive transfer is exercised through registered handlers elsewhere.
func TestSchedulerFencing_CompetingPlacements(t *testing.T) {
	for _, holder := range []string{"scheduler", "interactive", "none"} {
		for _, placement := range []string{"pool", "adhoc", "recovery", "reservation"} {
			t.Run(holder+"/"+placement, func(t *testing.T) {
				s, p, locator := adhocGuardHelperFixture(t)
				now := time.Now().UTC()
				schedulerGrant(t, s, p.Intent.Authority.TaskRef, func() time.Time { return now })
				if _, err := s.db.Exec(`UPDATE dispatch_lifecycle_handles SET holder_kind=?,phase=CASE WHEN ?='none' THEN 'released' ELSE 'active' END,expires_at=CASE WHEN ?='interactive' THEN NULL ELSE expires_at END WHERE authority_kind='task_execution'`, holder, holder, holder); err != nil {
					t.Fatal(err)
				}
				held := holder != "none"
				switch placement {
				case "pool":
					l := NewSQLiteTaskLeaser(s.DB(), "pool", []string{"codex", "engine"})
					input := runQueueInput()
					input.TaskID = p.Intent.Authority.TaskRef
					if err := l.Enqueue(t.Context(), input); err != nil {
						t.Fatal(err)
					}
					grant, err := l.LeaseTask(t.Context())
					if held && (!errors.Is(err, ErrQueueEmpty) || grant != nil) {
						t.Fatalf("pool granted through current %s head: grant=%v err=%v", holder, grant != nil, err)
					}
					if !held && (err != nil || grant == nil) {
						t.Fatalf("released head blocked pool: grant=%v err=%v", grant != nil, err)
					}
				case "adhoc":
					err := s.WithTx(t.Context(), func(tx storage.Store) error { return ReserveAdhocGuard(t.Context(), tx, p, locator) })
					if held && !errors.Is(err, model.ErrConflict) {
						t.Fatalf("ad hoc admitted through current %s head: %v", holder, err)
					}
					if !held && err != nil {
						t.Fatalf("released head blocked ad hoc: %v", err)
					}
				case "reservation":
					_, err := reservationPort(t, s).ReserveDispatchSession(t.Context(), reservationParams(t, s, p.Intent.Authority.TaskRef))
					if held && !errors.Is(err, model.ErrConflict) {
						t.Fatalf("dispatch reservation admitted through current %s head: %v", holder, err)
					}
					if !held && err != nil {
						t.Fatalf("released head blocked dispatch reservation: %v", err)
					}
				case "recovery":
					if err := s.WithTx(t.Context(), func(tx storage.Store) error {
						actual, err := SchedulerExecutionHeld(t.Context(), tx, p.Intent.Authority.TaskRef)
						if err == nil && actual != held {
							t.Errorf("recovery hold=%t for %s, want %t", actual, holder, held)
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}
