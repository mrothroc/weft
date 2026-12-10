package enqueue_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayload"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestPoolRunIdentityReproduction_ProviderAdmissionDedup(t *testing.T) {
	store := newTestDB(t)
	enqueuer := enqueue.NewSQLiteEnqueuer(store.DB())
	spec := poolIdentitySpec(t, "")
	for i := 0; i < 2; i++ {
		if err := enqueuer.Enqueue(t.Context(), spec); err != nil {
			t.Fatalf("enqueue copy %d: %v", i, err)
		}
	}
	var count int
	if err := store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM task_queue WHERE task_id=?`, spec.TaskID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("same pool admission inserted %d queue rows, want exactly one row on replay", count)
	}
}

func TestPoolRunIdentityReproduction_AcquisitionAttemptIndependentOfGeneration(t *testing.T) {
	// An expired tmpdir grant is held under its recorded allocation, not
	// re-granted, so the re-grant arm uses project_root, like the pluginserver
	// controls. The tmpdir hold has its own storage and end-to-end tests.
	t.Run("non_managed_project_root", func(t *testing.T) {
		testAcquisitionAttemptIndependentOfGeneration(t, daemonproto.ExternalEffectWorkspaceProject)
	})
	t.Run("unlabelled_managed_fence", func(t *testing.T) {
		testAcquisitionAttemptIndependentOfGeneration(t, "")
	})
}

func testAcquisitionAttemptIndependentOfGeneration(t *testing.T, kind string) {
	t.Helper()
	store := newTestDB(t)
	if err := enqueue.NewSQLiteEnqueuer(store.DB()).Enqueue(t.Context(), poolIdentitySpec(t, "")); err != nil {
		t.Fatal(err)
	}
	// Fencing headroom is independent of how many authenticated grants occurred.
	if _, err := store.DB().ExecContext(t.Context(), `UPDATE task_queue SET lease_generation=40 WHERE task_id=?`, "subject"); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	leaser := sqlite.NewSQLiteTaskLeaser(store.DB(), "worker", []string{"codex", "engine"})
	leaser.ConfigureExternalEffectWorkspaceKind(kind)
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	for epoch, generation := range []string{"41", "42"} {
		rec, err := leaser.LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if rec.LeaseGeneration != generation {
			t.Fatalf("positive control: generation=%q want=%q", rec.LeaseGeneration, generation)
		}
		lease, err := queuepayload.DecodeQueueLease(rec)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(lease)
		if err != nil {
			t.Fatal(err)
		}
		var wire struct {
			Run struct {
				ID      string `json:"run_id"`
				Attempt uint64 `json:"attempt"`
			} `json:"run_binding"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		if wire.Run.ID != "independent-run" || wire.Run.Attempt != uint64(epoch+1) {
			t.Errorf("grant %d at generation %s has run=%q attempt=%d; want independent-run attempt=%d, independent of generation", epoch+1, generation, wire.Run.ID, wire.Run.Attempt, epoch+1)
		}
		now = now.Add(2 * time.Minute)
		if kind == "" {
			assertExpiredUnlabelledGrantHeld(t, store, leaser, rec)
			return
		}
	}
}

func TestPoolRunIdentityReproduction_LegacyQueuedRowRefused(t *testing.T) {
	store := newTestDB(t)
	now := time.Now().UTC()
	row := seedPoolIdentityLegacyRow(t, store, "pending", "0", now)
	lease, err := sqlite.NewSQLiteTaskLeaser(store.DB(), "worker", []string{"codex", "engine"}).LeaseTask(t.Context())
	if err == nil {
		t.Fatalf("legacy row %s was acquired (grant present=%v); want run_identity_required refusal and new-dispatch remedy", row, lease != nil)
	}
	ref := worker.LeaseID(executor.LeaseRef{Token: row, Generation: "0"})
	if !strings.Contains(err.Error(), "run_identity_required") || !strings.Contains(err.Error(), "dispatch") || (!strings.Contains(err.Error(), row) && !strings.Contains(err.Error(), ref)) {
		t.Fatalf("legacy row refusal lacks row reference/reason/new-dispatch remedy: %v", err)
	}
}

func TestPoolRunIdentityReproduction_LegacyLiveRowCannotRenew(t *testing.T) {
	store := newTestDB(t)
	now := time.Date(2026, 10, 1, 1, 0, 0, 0, time.UTC)
	row := seedPoolIdentityLegacyRow(t, store, "leased", "7", now)
	leaser := sqlite.NewSQLiteTaskLeaser(store.DB(), "legacy-owner", []string{"codex", "engine"})
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: row, Generation: "7"}
	_, err := leaser.RenewLease(t.Context(), ref)
	if err == nil {
		t.Fatalf("legacy live row %s was renewed without run identity; want refusal requiring a new dispatch", row)
	}
	if !strings.Contains(err.Error(), "run_identity_required") || !strings.Contains(err.Error(), "dispatch") || (!strings.Contains(err.Error(), row) && !strings.Contains(err.Error(), worker.LeaseID(ref))) {
		t.Fatalf("legacy renewal refusal lacks row reference/reason/new-dispatch remedy: %v", err)
	}
}
