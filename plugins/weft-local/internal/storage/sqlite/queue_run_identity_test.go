package sqlite

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func runQueueInput() QueueTaskRecord {
	return QueueTaskRecord{TaskID: "subject", AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), RawPayload: []byte(`{"required_engine":"engine","task_spec":{"prompt":"work"}}`)}
}
func TestPoolAdmissionImmutableDedupAndConflict(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	input := runQueueInput()
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	replay := input
	replay.RawPayload = []byte(`{ "task_spec": { "prompt": "work" }, "required_engine": "engine" }`)
	if err := l.Enqueue(t.Context(), replay); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedup row count=%d err=%v", count, err)
	}
	for _, mutate := range []func(*QueueTaskRecord){func(r *QueueTaskRecord) { r.TaskID = "other" }, func(r *QueueTaskRecord) { r.Priority++ }, func(r *QueueTaskRecord) { r.ProjectRoot = "/other" }, func(r *QueueTaskRecord) { r.Run.RunID = "other-run" }, func(r *QueueTaskRecord) { r.Run.DispatchedAt = r.Run.DispatchedAt.Add(time.Second) }, func(r *QueueTaskRecord) { r.Run.PredecessorRunID = "prior" }, func(r *QueueTaskRecord) { r.RawPayload = []byte(`{"required_engine":"other"}`) }} {
		changed := input
		mutate(&changed)
		if err := l.Enqueue(t.Context(), changed); !errors.Is(err, ErrAdmissionConflict) {
			t.Fatalf("changed input not refused: %v", err)
		}
	}
	other := input
	other.AdmissionKey = poolidentity.Key()
	if err := l.Enqueue(t.Context(), other); !errors.Is(err, ErrAdmissionConflict) {
		t.Fatalf("same run at second key admitted: %v", err)
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET status='completed'`); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT count(*) FROM task_queue`).Scan(&count); err != nil || count != 1 {
		t.Fatal("terminal replay duplicated row")
	}
}
func TestPoolAttemptIndependentFromGeneration(t *testing.T) {
	testExpiredEffectEligibility(t, testPoolAttemptIndependentFromGeneration)
}

func testPoolAttemptIndependentFromGeneration(t *testing.T, nonManaged bool) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	configureEffectExpiryControl(l, nonManaged)
	input := runQueueInput()
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	if _, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=40`); err != nil {
		t.Fatal(err)
	}
	first, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if first.Run.Attempt != 1 || first.LeaseGeneration != "41" || first.Run.RunID != input.Run.RunID {
		t.Fatalf("first attempt=%d generation=%s", first.Run.Attempt, first.LeaseGeneration)
	}
	ref := first.Run.Lease
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: first.TaskID, Lease: ref, Run: first.Run})
	if _, err := l.RenewLease(ctx, ref); err != nil {
		t.Fatal(err)
	}
	var attempt int
	if err := s.DB().QueryRow(`SELECT run_attempt FROM task_queue`).Scan(&attempt); err != nil || attempt != 1 {
		t.Fatal("renewal changed attempt")
	}
	now = now.Add(10 * time.Minute)
	second, err := l.LeaseTask(t.Context())
	if !nonManaged {
		assertEffectExpiryHeld(t, s, first, second, err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if second.Run.Attempt != 2 || second.LeaseGeneration != "42" || second.Run.RunID != first.Run.RunID || second.Run.Lease == ref {
		t.Fatalf("second attempt=%d generation=%s", second.Run.Attempt, second.LeaseGeneration)
	}
	if _, err := l.RenewLease(ctx, ref); err == nil {
		t.Fatal("stale writer renewed")
	}
	forged := second.Run
	forged.Attempt++
	bound := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: second.TaskID, Lease: second.Run.Lease, Run: forged})
	effects := 0
	if err := l.WithLeaseMutation(bound, s, false, func(context.Context, storage.Store) error { effects++; return nil }); err == nil || effects != 0 {
		t.Fatal("forged attempt admitted mutation")
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=lease_generation+1`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB().QueryRow(`SELECT run_attempt FROM task_queue`).Scan(&attempt); err != nil || attempt != 2 {
		t.Fatal("fencing generation advanced run attempt")
	}
}
func TestPoolLegacyRefusalAndValidRowProgress(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	now := l.now().UTC()
	if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,lease_expires_at) VALUES('legacy-row','subject','{"required_engine":"engine"}','pending','owner',7,?)`, timefmt.Format(now.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	_, err := l.LeaseTask(t.Context())
	var refusal *RunIdentityRequiredError
	if !errors.As(err, &refusal) || refusal.TaskID != "subject" || refusal.LeaseID != worker.LeaseID(executor.LeaseRef{Token: "legacy-row", Generation: "7"}) || strings.Contains(err.Error(), "legacy-row") || refusal.Reason() != "run_identity_required" || !strings.Contains(err.Error(), "new dispatch") {
		t.Fatalf("legacy refusal=%v", err)
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET status='leased' WHERE id='legacy-row'`); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: "legacy-row", Generation: "7"}
	if _, err := l.RenewLease(t.Context(), ref); !errors.As(err, &refusal) {
		t.Fatalf("legacy renewal=%v", err)
	}
	if _, _, err := l.RebindLease(t.Context(), ref, "execution"); !errors.As(err, &refusal) {
		t.Fatalf("legacy rebind=%v", err)
	}
	input := runQueueInput()
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil || grant.Run.RunID != input.Run.RunID {
		t.Fatalf("valid row stalled: %v", err)
	}
}
func TestPoolConcurrentDedupAndGrant(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	input := runQueueInput()
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Enqueue(context.Background(), input); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	var mu sync.Mutex
	grants := 0
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			grant, err := l.LeaseTask(context.Background())
			if errors.Is(err, ErrQueueEmpty) {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			grants++
			if grant.Run.Attempt != 1 {
				t.Error("concurrent grant allocated extra attempt")
			}
		}()
	}
	wg.Wait()
	var count, attempt int
	if err := s.DB().QueryRow(`SELECT count(*),max(run_attempt) FROM task_queue`).Scan(&count, &attempt); err != nil || count != 1 || attempt != 1 || grants != 1 {
		t.Fatalf("rows=%d attempts=%d grants=%d err=%v", count, attempt, grants, err)
	}
}
func TestPoolAttemptHeadroomAndInvalidPayloadConsumeNone(t *testing.T) {
	for _, column := range []string{"run_attempt", "lease_generation"} {
		t.Run(column, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
			input := runQueueInput()
			if err := l.Enqueue(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(`UPDATE task_queue SET `+column+`=?`, int64(math.MaxInt64)); err != nil {
				t.Fatal(err)
			}
			if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("exhausted counter admitted: %v", err)
			}
		})
	}
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	bad := runQueueInput()
	if err := l.Enqueue(t.Context(), bad); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET task_spec='{"required_engine":"engine","contract":{"revision_budget":"malformed"}}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatal(err)
	}
	var attempt, generation int
	if err := s.DB().QueryRow(`SELECT run_attempt,lease_generation FROM task_queue`).Scan(&attempt, &generation); err != nil || attempt != 0 || generation != 0 {
		t.Fatal("invalid payload consumed grant")
	}
	good := runQueueInput()
	if err := l.Enqueue(t.Context(), good); err != nil {
		t.Fatal(err)
	}
	if grant, err := l.LeaseTask(t.Context()); err != nil || grant.Run.RunID != good.Run.RunID {
		t.Fatal("malformed row stalled valid work")
	}
}

func TestPoolAdmissionIndexesRefuseDuplicateIdentity(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	input := runQueueInput()
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct{ key, run string }{{input.AdmissionKey, "other-run"}, {"other-key", input.Run.RunID}} {
		if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt) VALUES(?,?,'{"required_engine":"engine"}',?,'fixture',?,?,'pool',0)`, poolidentity.Key(), "subject", change.key, change.run, timefmt.Format(input.Run.DispatchedAt)); err == nil {
			t.Fatal("database allowed duplicate admission identity")
		}
	}
}

func TestPoolCompletionLockFenceDoesNotAllocateAttempt(t *testing.T) {
	f := newCompletionFixture(t, "leased", 40)
	var before int64
	if err := f.store.DB().QueryRow(`SELECT run_attempt FROM task_queue WHERE id=?`, f.old.QueueID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := f.reclaim(t.Context()); err != nil {
		t.Fatal(err)
	}
	var attempt, generation int64
	if err := f.store.DB().QueryRow(`SELECT run_attempt,lease_generation FROM task_queue WHERE id=?`, f.old.QueueID).Scan(&attempt, &generation); err != nil {
		t.Fatal(err)
	}
	if attempt != before || generation != 41 {
		t.Fatalf("completion fence changed attempt: attempt=%d previous=%d generation=%d", attempt, before, generation)
	}
}

func TestPoolSavedGrantResolverAndRebindPreserveAttempt(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"codex", "engine"})
	input := runQueueInput()
	if err := l.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2040, 1, 1, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.LeaseToken, LeaseGeneration: grant.LeaseGeneration, ExecutionID: "saved-execution", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
	if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	saved := executor.LeaseBinding{ExecutionID: cp.ExecutionID, TaskID: grant.TaskID, Lease: grant.Run.Lease}
	var before string
	if err := s.DB().QueryRow(`SELECT lease_expires_at FROM task_queue`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	run, err := l.ResolveRunBinding(t.Context(), saved)
	if err != nil || !run.Equal(grant.Run) {
		t.Fatalf("saved resolver changed binding: %v", err)
	}
	var after string
	if err := s.DB().QueryRow(`SELECT lease_expires_at FROM task_queue`).Scan(&after); err != nil || after != before {
		t.Fatal("read-only resolver renewed grant")
	}
	now = now.Add(time.Minute)
	_, durable, err := l.RebindLease(t.Context(), saved.Lease, saved.ExecutionID)
	if err != nil || !durable.Run.Equal(run) {
		t.Fatalf("same-grant rebind changed attempt: %v", err)
	}
	saved.ExecutionID = "foreign-saved-execution"
	if _, err := l.ResolveRunBinding(t.Context(), saved); err == nil {
		t.Fatal("resolver accepted unknown execution")
	}
}
