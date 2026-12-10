package sqlite

import (
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestEffectClassificationHoldsMissingOriginAfterReopen(t *testing.T) {
	for _, tc := range []struct {
		name        string
		processHold bool
	}{{"effect_only", false}, {"effect_and_process", true}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "queue.db")
			s, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			task := sessionTask(t, s)
			now := time.Now().UTC()
			newLeaser := func(s *SQLiteStore) *SQLiteTaskLeaser {
				l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
				l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
				if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
					t.Fatal(err)
				}
				if tc.processHold {
					if err := l.ConfigureProcessDrainPolicy("local", 1); err != nil {
						t.Fatal(err)
					}
				}
				return l
			}
			ctx := t.Context()
			l := newLeaser(s)
			input := runQueueInput()
			input.TaskID = task.ID
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(ctx)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			check := func(s *SQLiteStore, l *SQLiteTaskLeaser) {
				t.Helper()
				if next, err := l.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
					t.Fatalf("expired grant received a replacement: %v", err)
				}
				var state, reason string
				if err := s.DB().QueryRow("SELECT external_effect_recovery_state,COALESCE(external_effect_recovery_reason,'') FROM task_queue WHERE id=?", grant.RowID).Scan(&state, &reason); err != nil {
					t.Fatal(err)
				}
				if state != "held" || reason != "runtime_origin_unverified" {
					t.Fatalf("missing origin custody = %s, %s, want held, runtime_origin_unverified", state, reason)
				}
				history, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
				if err != nil {
					t.Fatal(err)
				}
				matching := 0
				for _, entry := range history {
					if entry.Reason == "external-effect recovery: runtime_origin_unverified" {
						matching++
					}
				}
				if matching != 1 {
					t.Fatalf("hold history entries = %d, want 1", matching)
				}
				holds, err := s.ListProcessHolds(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !tc.processHold && len(holds) != 0 {
					t.Fatal("effect-only hold consumed process capacity")
				}
				if tc.processHold && (len(holds) != 1 || holds[0].Lease.Generation != grant.LeaseGeneration || holds[0].CapacityState != "held") {
					t.Fatal("process capacity did not retain the original grant")
				}
				var fence int64
				if err := s.DB().QueryRow("SELECT lease_generation FROM task_queue WHERE id=?", grant.RowID).Scan(&fence); err != nil {
					t.Fatal(err)
				}
				if strconv.FormatInt(fence-1, 10) != grant.LeaseGeneration {
					t.Fatal("retirement was repeated")
				}
			}
			check(s, l)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reopened.Close() }()
			check(reopened, newLeaser(reopened))
			if tc.processHold {
				holds, err := reopened.ListProcessHolds(ctx)
				if err != nil {
					t.Fatal(err)
				}
				receipt, err := releaseProcessTest(t, reopened, releaseIntent(holds[0].ID), "uid:123", nil)
				if err != nil || receipt.Audit.QueueEffect != "still_held" {
					t.Fatalf("process release did not preserve the effect hold: effect=%q err=%v", receipt.Audit.QueueEffect, err)
				}
				if state := externalEffectState(t, reopened, grant.RowID); state != "held" {
					t.Fatalf("process release changed effect state to %q", state)
				}
				var status string
				if err := reopened.DB().QueryRow("SELECT status FROM task_queue WHERE id=?", grant.RowID).Scan(&status); err != nil || status != "leased" {
					t.Fatalf("process release changed queue disposition: status=%q err=%v", status, err)
				}
			}
		})
	}
}
