package sqlite

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestExternalEffectAdmissionDeclineRecordsPreEntry(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	l.ConfigureBoundAdmissionContract(true)
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{TaskID: grant.TaskID, Run: grant.Run, Lease: grant.Run.Lease})
	if err := l.DeclineLease(ctx, grant.Run.Lease); err != nil {
		t.Fatal(err)
	}
	if got := externalEffectState(t, s, grant.RowID); got != "pre_entry_verified" {
		t.Fatalf("declined acquisition state = %q, want pre_entry_verified", got)
	}
}

func TestExternalEffectUndeliveredPreparedExpiry(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	now := time.Now()
	if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTaskPrepared(t.Context(), s, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	reason, err := l.ResolvePreparedLease(t.Context(), grant)
	if reason != executor.LeaseLossExpired || err != nil {
		t.Fatalf("resolve expired prepare: reason=%s err=%v", reason, err)
	}
	if got := externalEffectState(t, s, grant.RowID); got != "evidence_required" {
		t.Fatalf("ordinary resolution changed acquisition state to %q", got)
	}
	reason, err = l.ResolveUnpublishedPreparedLease(t.Context(), grant)
	if reason != executor.LeaseLossExpired || err != nil {
		t.Fatalf("resolve expired unpublished prepare: reason=%s err=%v", reason, err)
	}
	if got := externalEffectState(t, s, grant.RowID); got != "pre_entry_verified" {
		t.Fatalf("undelivered acquisition state = %q, want pre_entry_verified", got)
	}
	next, err := l.LeaseTask(t.Context())
	if err != nil || next == nil || next.RowID != grant.RowID || next.LeaseGeneration == grant.LeaseGeneration || next.Run.Attempt != grant.Run.Attempt+1 {
		t.Fatalf("unpublished expiry did not admit one fresh grant: %v", err)
	}
}

func TestGrantAcknowledgementRebind(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sameProof   bool
		acknowledge bool
		want        string
	}{
		{"same_proof", true, false, "unacknowledged"},
		{"without_proof", false, false, "unknown"},
		{"acknowledged", false, true, "acknowledged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			leaser := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
			leaser.ConfigureBoundAdmissionContract(true)
			if err := leaser.Enqueue(t.Context(), runQueueInput()); err != nil {
				t.Fatal(err)
			}
			grant, err := leaser.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ref := grant.Run.Lease
			binding := executor.LeaseBinding{Run: grant.Run, Lease: ref, TaskID: grant.TaskID, ExecutionID: "saved-execution"}
			ctx := executor.WithLeaseBinding(t.Context(), binding)
			state := func() string {
				t.Helper()
				var value string
				if err := s.DB().QueryRow("SELECT grant_acknowledgement_state FROM task_queue WHERE id=?", grant.RowID).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			rollback := errors.New("abort admission")
			err = leaser.WithLeaseMutation(ctx, s, false, func(ctx context.Context, _ storage.Store) error {
				if err := leaser.AcknowledgeGrant(ctx); err != nil {
					return err
				}
				return rollback
			})
			if !errors.Is(err, rollback) || state() != "unacknowledged" {
				t.Fatalf("acknowledgement escaped admission rollback: %v", err)
			}
			if tc.acknowledge {
				err = leaser.WithLeaseMutation(ctx, s, false, func(ctx context.Context, _ storage.Store) error {
					return leaser.AcknowledgeGrant(ctx)
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			checkpoint := executor.BuildGateCheckpoint(executor.GateCheckpointParams{
				TaskID: binding.TaskID, LeaseToken: ref.Token, LeaseGeneration: ref.Generation,
				ExecutionID: binding.ExecutionID, WorkspacePath: t.TempDir(), GateNames: []string{"inspect"},
			})
			if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), checkpoint); err != nil {
				t.Fatal(err)
			}
			resumed := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
			resumed.ConfigureBoundAdmissionContract(tc.sameProof)
			if _, _, _, err := resumed.RebindLeaseWithCompletionLock(ctx, ref, binding.ExecutionID); err != nil {
				t.Fatal(err)
			}
			if got := state(); got != tc.want {
				t.Fatalf("rebound acknowledgement = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTasklessGrantAcknowledgementLeavesStateUnknown(t *testing.T) {
	s := newTestStore(t)
	leaser := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	leaser.ConfigureBoundAdmissionContract(true)
	if err := leaser.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	// The public enqueue path requires a task. Exercise the shared admission
	// writer against a taskless row supplied directly by the fixture.
	if _, err := s.DB().Exec("UPDATE task_queue SET task_id=''"); err != nil {
		t.Fatal(err)
	}
	grant, err := leaser.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{
		TaskID: grant.TaskID, ExecutionID: "fixture-execution", Run: grant.Run, Lease: grant.Run.Lease,
	})
	if err := leaser.WithLeaseMutation(ctx, s, false, func(ctx context.Context, _ storage.Store) error {
		return leaser.AcknowledgeGrant(ctx)
	}); err != nil {
		t.Fatalf("taskless grant admission failed: %v", err)
	}
	var state string
	if err := s.DB().QueryRow("SELECT grant_acknowledgement_state FROM task_queue WHERE id=?", grant.RowID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "unknown" {
		t.Fatalf("taskless grant acknowledgement = %q, want unknown", state)
	}
}

func externalEffectState(t *testing.T, s *SQLiteStore, row string) string {
	t.Helper()
	var state string
	if err := s.DB().QueryRowContext(t.Context(), `SELECT external_effect_recovery_state FROM task_queue WHERE id=?`, row).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}
