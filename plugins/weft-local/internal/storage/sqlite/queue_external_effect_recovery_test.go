package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func testExpiredEffectEligibility(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	t.Run("unclassified", func(t *testing.T) { run(t, false) })
	t.Run("non_managed", func(t *testing.T) { run(t, true) })
}

// configureEffectExpiryControl selects a kind whose expired grant is re-admitted
// without effect evidence. Project-root is that kind; an expired tmpdir grant
// is held instead (TestExpiredTmpdirGrantIsHeldInTheLiveHoldShape).
func configureEffectExpiryControl(leaser *SQLiteTaskLeaser, nonManaged bool) {
	if nonManaged {
		leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceProject)
	}
}

func assertEffectExpiryHeld(t *testing.T, s *SQLiteStore, original *QueueLeaseRecord, grant *QueueLeaseRecord, err error) {
	t.Helper()
	if grant != nil || !errors.Is(err, ErrQueueEmpty) || externalEffectState(t, s, original.RowID) != "held" {
		t.Fatalf("expired acquisition was not held: grant present=%t, err=%v", grant != nil, err)
	}
	var generation string
	if err := s.DB().QueryRow(`SELECT json_extract(external_effect_recovery_grant,'$.Generation')
		FROM task_queue WHERE id=?`, original.RowID).Scan(&generation); err != nil || generation != original.LeaseGeneration {
		t.Fatalf("held acquisition lost original generation: %q, %v", generation, err)
	}
}

func TestQueueExternalEffectRecoveryEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, status, state string
		eligible            bool
	}{
		{"expired_unclassified", "leased", "evidence_required", false},
		{"pending_unclassified", "pending", "evidence_required", false},
		{"pending_held", "pending", "held", false},
		{"expired_pre_entry", "leased", "pre_entry_verified", true},
		{"expired_non_managed", "leased", "out_of_scope", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			store := newTestStore(t)
			leaser := NewSQLiteTaskLeaser(store.DB(), "original", []string{"engine"})
			if err := leaser.Enqueue(ctx, QueueTaskRecord{
				AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
				TaskID: "task", RawPayload: []byte(`{"task_spec":{"title":"work"},"required_engine":"engine"}`),
			}); err != nil {
				t.Fatal(err)
			}
			original, err := leaser.LeaseTask(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// The synthetic column lets the same candidate fixture exercise
			// the allocation predicate on either side of the schema upgrade.
			var columns int
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('task_queue')
				WHERE name='external_effect_recovery_state'`).Scan(&columns); err != nil {
				t.Fatal(err)
			}
			if columns == 0 {
				if _, err := store.DB().ExecContext(ctx, `ALTER TABLE task_queue
					ADD COLUMN external_effect_recovery_state TEXT`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.DB().ExecContext(ctx, `UPDATE task_queue
				SET status=?, external_effect_recovery_state=?, lease_expires_at=datetime('now','-1 hour') WHERE id=?`,
				tc.status, tc.state, original.RowID); err != nil {
				t.Fatal(err)
			}

			replacement := NewSQLiteTaskLeaser(store.DB(), "replacement", []string{"engine"})
			grant, err := replacement.LeaseTask(ctx)
			if tc.eligible {
				if err != nil || grant == nil || grant.RowID != original.RowID || grant.Run.Attempt != original.Run.Attempt+1 {
					t.Fatalf("eligible acquisition was not re-granted: grant=%+v err=%v", grant, err)
				}
				var state string
				if err := store.DB().QueryRowContext(ctx, `SELECT external_effect_recovery_state
					FROM task_queue WHERE id=?`, original.RowID).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state != "evidence_required" {
					t.Fatalf("replacement state = %q, want evidence_required for a binding without a label", state)
				}
				return
			}
			if grant != nil || !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("%s acquisition was re-granted: grant present=%t, err=%v, want no grant and ErrQueueEmpty", tc.state, grant != nil, err)
			}
			var attempt uint64
			if err := store.DB().QueryRowContext(ctx, `SELECT run_attempt FROM task_queue WHERE id=?`, original.RowID).Scan(&attempt); err != nil {
				t.Fatal(err)
			}
			if attempt != original.Run.Attempt {
				t.Fatalf("refused allocation advanced run attempt to %d", attempt)
			}
		})
	}
}

func TestExternalEffectRecoveryUpgradeThroughOpener(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "storage.db")
	store, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	historicalDDL, err := os.ReadFile("testdata/external_effect_recovery_old_queue.sql")
	if err != nil {
		t.Fatal(err)
	}
	db := store.DB()
	if _, err := db.Exec("DROP TABLE task_queue; DROP TABLE external_effect_pre_entry_decisions"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(historicalDDL)); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, status string
		attempt      any
		generation   int
		leasedAt     any
		state        string
	}{
		{"never_granted", "pending", 0, 0, nil, "out_of_scope"},
		{"expired", "leased", 1, 1, "2026-01-01 00:00:00", "evidence_required"},
		{"previously_pending", "pending", 1, 2, nil, "evidence_required"},
		{"zero_attempt_prior_generation", "pending", 0, 1, nil, "evidence_required"},
		{"legacy_generation", "pending", nil, 1, nil, "evidence_required"},
		{"legacy_leased_at", "pending", nil, 0, "2026-01-01 00:00:00", "evidence_required"},
		{"legacy_never_granted", "pending", nil, 0, nil, "out_of_scope"},
		{"completed", "completed", 1, 1, nil, "out_of_scope"},
		{"failed", "failed", 1, 1, nil, "out_of_scope"},
	}
	for _, tc := range cases {
		if _, err := db.Exec(`INSERT INTO task_queue
			(id, task_id, task_spec, status, run_attempt, lease_generation, leased_at)
			VALUES (?, ?, '{}', ?, ?, ?, ?)`, tc.name, tc.name, tc.status, tc.attempt, tc.generation, tc.leasedAt); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE _weft_meta SET value='74' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = upgraded.Close() }()
	t.Run("custody_columns", func(t *testing.T) { assertEffectRetirementColumns(t, upgraded) })
	for _, tc := range cases {
		var state string
		if err := upgraded.DB().QueryRow(`SELECT external_effect_recovery_state FROM task_queue WHERE id=?`, tc.name).Scan(&state); err != nil {
			t.Fatalf("upgraded queue lacks effect recovery state: %v", err)
		}
		if state != tc.state {
			t.Errorf("%s migrated to %q, want %q", tc.name, state, tc.state)
		}
	}
	var ack string
	if err := upgraded.DB().QueryRow("SELECT grant_acknowledgement_state FROM task_queue WHERE id='expired'").Scan(&ack); err != nil || ack != "unknown" {
		t.Fatalf("historical acknowledgement = %q, want unknown: %v", ack, err)
	}
}
