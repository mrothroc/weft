package enqueue_test

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestPoolRunIdentityCharacterization_RenewalPreservesGrantAndReanchors(t *testing.T) {
	store := newTestDB(t)
	if err := enqueue.NewSQLiteEnqueuer(store.DB()).Enqueue(t.Context(), poolIdentitySpec(t, "")); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	leaser := sqlite.NewSQLiteTaskLeaser(store.DB(), "worker", []string{"codex", "engine"})
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: grant.LeaseToken, Generation: grant.LeaseGeneration}
	for i := 0; i < 2; i++ {
		now = now.Add(10 * time.Second)
		ack, err := leaser.RenewLease(t.Context(), ref)
		if err != nil || ack.Lease != ref || !ack.ServerTime.Equal(now) || !ack.ExpiresAt.Equal(now.Add(time.Minute)) {
			t.Fatalf("renewal=%+v error=%v; want unchanged grant with expiry reanchored at now+TTL", ack, err)
		}
	}
}

func TestPoolRunIdentityCharacterization_RootRefusalAndStaleGrantFencing(t *testing.T) {
	// An expired tmpdir grant is held under its recorded allocation, not
	// re-granted, so the re-grant arm uses project_root, like the pluginserver
	// controls. The tmpdir hold has its own storage and end-to-end tests.
	t.Run("non_managed_project_root", func(t *testing.T) {
		testRootRefusalAndStaleGrantFencing(t, daemonproto.ExternalEffectWorkspaceProject)
	})
	t.Run("unlabelled_managed_fence", func(t *testing.T) {
		testRootRefusalAndStaleGrantFencing(t, "")
	})
}

func testRootRefusalAndStaleGrantFencing(t *testing.T, kind string) {
	t.Helper()
	store := newTestDB(t)
	if err := enqueue.NewSQLiteEnqueuer(store.DB()).Enqueue(t.Context(), poolIdentitySpec(t, "root-a")); err != nil {
		t.Fatal(err)
	}
	wrong := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "wrong", "root-b", []string{"codex", "engine"})
	wrong.ConfigureExternalEffectWorkspaceKind(kind)
	if _, err := wrong.LeaseTask(t.Context()); !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("wrong root lease error=%v, want no eligible work", err)
	}
	var generation int
	if err := store.DB().QueryRowContext(t.Context(), `SELECT lease_generation FROM task_queue WHERE task_id=?`, "subject").Scan(&generation); err != nil || generation != 0 {
		t.Fatalf("pre-grant refusal changed generation=%d error=%v", generation, err)
	}
	now := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	first := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "first", "root-a", []string{"codex", "engine"})
	second := sqlite.NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "second", "root-a", []string{"codex", "engine"})
	for _, leaser := range []*sqlite.SQLiteTaskLeaser{first, second} {
		leaser.ConfigureExternalEffectWorkspaceKind(kind)
		if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
	}
	a, err := first.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if kind == "" {
		assertExpiredUnlabelledGrantHeld(t, store, second, a)
		return
	}
	b, err := second.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if a.LeaseToken != b.LeaseToken || a.LeaseGeneration == b.LeaseGeneration || a.TaskID != "subject" {
		t.Fatalf("successor must keep row token and fence the old generation: first=%+v second=%+v", a, b)
	}
	if _, err := first.RenewLease(t.Context(), executor.LeaseRef{Token: a.LeaseToken, Generation: a.LeaseGeneration}); err == nil {
		t.Fatal("stale grant renewed over its successor")
	}
	if err := first.UpdateStatus(t.Context(), a.LeaseToken, "completed"); err == nil {
		t.Fatal("stale grant terminalized its successor")
	}
	if err := second.UpdateStatus(t.Context(), b.LeaseToken, "completed"); err != nil {
		t.Fatalf("successor terminal report refused: %v", err)
	}
}

func assertExpiredUnlabelledGrantHeld(t *testing.T, store *sqlite.SQLiteStore, leaser *sqlite.SQLiteTaskLeaser, original *sqlite.QueueLeaseRecord) {
	t.Helper()
	successor, err := leaser.LeaseTask(t.Context())
	if successor != nil {
		t.Fatalf("expired unlabelled grant received a successor at generation %s", successor.LeaseGeneration)
	}
	if !errors.Is(err, sqlite.ErrQueueEmpty) {
		t.Fatalf("expired unlabelled grant lease error=%v, want queue empty", err)
	}
	var state, originalGeneration string
	var fence int64
	if err := store.DB().QueryRowContext(t.Context(),
		`SELECT external_effect_recovery_state, lease_generation,
		  json_extract(external_effect_recovery_grant,'$.Generation') FROM task_queue WHERE id=?`, original.RowID,
	).Scan(&state, &fence, &originalGeneration); err != nil {
		t.Fatal(err)
	}
	if state != "held" || originalGeneration != original.LeaseGeneration || strconv.FormatInt(fence-1, 10) != original.LeaseGeneration {
		t.Fatalf("expired grant state=%q original=%q fence=%d, want held with original generation %q", state, originalGeneration, fence, original.LeaseGeneration)
	}
}
