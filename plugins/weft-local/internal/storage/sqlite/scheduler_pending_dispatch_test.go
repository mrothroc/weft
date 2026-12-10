package sqlite

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSchedulerPendingDispatchIsNotAnExecutionHolder(t *testing.T) {
	s, p, _, raw, payload := acceptanceFixture(t)
	if _, err := s.AcceptDispatch(t.Context(), raw, payload); err != nil {
		t.Fatal(err)
	}
	worker := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker", p.Binding.RepoRoot, []string{"codex"})
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	a, _, err := s.GrantSchedulerAcquisition(t.Context(), p.Binding.TaskID, p.Binding.RepoRoot, "daemon", time.Minute, clock, func(tx storage.Store) error {
		return schedulerTestClaim(t.Context(), tx, p.Binding.TaskID, "daemon", now)
	})
	if err != nil {
		t.Fatalf("accepted pending intent with no worker attempt must permit scheduler acquisition: %v", err)
	}
	if _, err = worker.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("worker acquired while scheduler head is active: %v", err)
	}
	progress := schedulerParams(t, a, "progress")
	if _, err = s.ApplySchedulerLifecycle(t.Context(), progress, clock, schedulerProgress(t.Context(), p.Binding.TaskID)); err != nil {
		t.Fatalf("pending intent blocked current scheduler progress: %v", err)
	}
	if _, err = s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerNack, 0, clock, func(tx storage.Store) error {
		return schedulerTestClaim(t.Context(), tx, p.Binding.TaskID, "", now)
	}); err != nil {
		t.Fatal(err)
	}
	grant, err := worker.LeaseTask(t.Context())
	if err != nil || grant == nil || grant.Run.RunID != p.Binding.RunID {
		t.Fatalf("scheduler release must preserve the accepted queued occurrence: %v", err)
	}
	if _, _, err = s.GrantSchedulerAcquisition(t.Context(), p.Binding.TaskID, p.Binding.RepoRoot, "daemon", time.Minute, clock, func(storage.Store) error {
		t.Error("live worker hold reached scheduler claim")
		return nil
	}); err == nil {
		t.Fatal("scheduler stole the worker's acquired occurrence")
	}
	_, err = s.ApplySchedulerLifecycle(t.Context(), progress, clock, schedulerProgress(t.Context(), p.Binding.TaskID))
	schedulerFence(t, err)
}

func TestSchedulerRetriedOrUnknownPendingDispatchStillCompetes(t *testing.T) {
	for _, history := range []string{"unknown", "retried"} {
		t.Run(history, func(t *testing.T) {
			s, p, _, raw, payload := acceptanceFixture(t)
			if _, err := s.AcceptDispatch(t.Context(), raw, payload); err != nil {
				t.Fatal(err)
			}
			// Exercise retained queue-history classification, not a fabricated grant.
			statement := `UPDATE task_queue SET run_attempt=NULL WHERE task_id=?`
			if history == "retried" {
				statement = `UPDATE task_queue SET run_attempt=1 WHERE task_id=?`
			}
			if _, err := s.db.Exec(statement, p.Binding.TaskID); err != nil {
				t.Fatal(err)
			}
			entered := false
			_, _, err := s.GrantSchedulerAcquisition(t.Context(), p.Binding.TaskID, p.Binding.RepoRoot, "daemon", time.Minute, time.Now, func(tx storage.Store) error {
				entered = true
				return schedulerTestClaim(t.Context(), tx, p.Binding.TaskID, "daemon", time.Now().UTC())
			})
			if err == nil || entered {
				t.Fatalf("%s pending history must exclude scheduler before claim: entered=%t err=%v", history, entered, err)
			}
		})
	}
}
