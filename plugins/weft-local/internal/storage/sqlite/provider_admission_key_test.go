package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestProviderAdmissionKeySavedGrant(t *testing.T) {
	testExpiredEffectEligibility(t, testProviderAdmissionKeySavedGrant)
}

func testProviderAdmissionKeySavedGrant(t *testing.T, nonManaged bool) {
	for _, version := range []int{0, 1, 2} {
		t.Run(map[int]string{0: "pre-upgrade", 1: "v1", 2: "v2"}[version], func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"engine"})
			configureEffectExpiryControl(l, nonManaged)
			input := runQueueInput()
			if err := l.Enqueue(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			requested := version
			if requested == 0 {
				requested = 1
			}
			var captured executor.RunBinding
			grant, err := l.LeaseTaskPreparedVersion(t.Context(), s, requested, func(_ context.Context, _ storage.Store, r *QueueLeaseRecord) error { captured = r.Run; return nil })
			if err != nil {
				t.Fatal(err)
			}
			if !captured.Equal(grant.Run) {
				t.Fatal("grant was changed after capture")
			}
			if version == 0 {
				if _, err = s.DB().Exec(`UPDATE task_queue SET grant_run_contract_version=NULL WHERE id=?`, grant.RowID); err != nil {
					t.Fatal(err)
				}
			}
			cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: grant.TaskID, LeaseToken: grant.LeaseToken, LeaseGeneration: grant.LeaseGeneration, ExecutionID: "saved-execution", WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
			if err = NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
			// Reopen the physical database, not merely a new in-memory leaser.
			path, root := s.dbPath, s.projectRoot
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
			next := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"engine"})
			saved := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: cp.ExecutionID, Lease: grant.Run.Lease}
			recovered, err := next.ResolveRunBinding(t.Context(), saved)
			if err != nil || !recovered.Equal(grant.Run) {
				t.Fatal("saved representation changed", err)
			}
			if _, err = next.ResolvePreparedLease(t.Context(), grant); err != nil {
				t.Fatal(err)
			}
			_, rebound, err := next.RebindLease(t.Context(), saved.Lease, saved.ExecutionID)
			if err != nil || !rebound.Run.Equal(grant.Run) {
				t.Fatal("rebind changed representation", err)
			}
			want := ""
			if version == 2 {
				want = input.AdmissionKey
			}
			if recovered.ProviderAdmissionKey != want {
				t.Fatal("old acquisition enriched or key lost")
			}
			if version != 2 {
				var missing *executor.MissingProviderAdmissionKeyError
				if err = executor.RequireProviderAdmissionKey(recovered); !errors.As(err, &missing) {
					t.Fatal("old grant did not fail selection with typed missing key", err)
				}
			}
			// Expiry creates a new acquisition, which may negotiate v2.
			if _, err = s.DB().Exec(`UPDATE task_queue SET lease_expires_at=? WHERE id=?`, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), grant.RowID); err != nil {
				t.Fatal(err)
			}
			fresh, err := next.LeaseTaskPreparedVersion(t.Context(), s, 2, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
			if !nonManaged {
				assertEffectExpiryHeld(t, s, grant, fresh, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if fresh.Run.ProviderAdmissionKey != input.AdmissionKey || fresh.Run.RunID != input.Run.RunID || fresh.Run.Attempt != grant.Run.Attempt+1 || fresh.LeaseGeneration == grant.LeaseGeneration {
				t.Fatal("re-acquisition changed admitted pair")
			}
			effects := 0
			for _, task := range []string{"different-task", fresh.TaskID} {
				native := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: fresh.Run, Lease: fresh.Run.Lease, TaskID: task})
				err = next.WithLeaseMutation(native, s, false, func(context.Context, storage.Store) error { effects++; return nil })
				if task != fresh.TaskID && !errors.Is(err, executor.ErrLeaseLost) {
					t.Fatal("wrong task was not typed refusal", err)
				}
				if task == fresh.TaskID && err != nil {
					t.Fatal("matching admitted task refused", err)
				}
			}
			if effects != 1 {
				t.Fatal("wrong task reached native effect")
			}
			// Stale attempt/generation and a key from another admission both fail natively.
			oldctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: grant.Run, Lease: grant.Run.Lease})
			if _, err = next.RenewLease(oldctx, grant.Run.Lease); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatal("stale grant revived")
			}
			wrong := fresh.Run
			wrong.ProviderAdmissionKey = "different-key"
			wrongctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: wrong, Lease: wrong.Lease})
			if _, err = next.RenewLease(wrongctx, wrong.Lease); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatal("wrong admission key renewed")
			}
			for _, mutate := range []func(*executor.RunBinding){func(r *executor.RunBinding) { r.RunID = "different-run" }, func(r *executor.RunBinding) { r.Placement = "adhoc" }, func(r *executor.RunBinding) { r.PredecessorRunID = "different-origin" }} {
				changed := fresh.Run
				mutate(&changed)
				changedctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: changed, Lease: changed.Lease})
				if _, err = next.RenewLease(changedctx, changed.Lease); !errors.Is(err, executor.ErrLeaseLost) {
					t.Fatal("changed admitted identity renewed", err)
				}
			}
		})
	}
}

func TestProviderAdmissionKeyMigration(t *testing.T) {
	// Start from retained historical DDL, advance only to the old current version,
	// and let the production opener perform the new sequential migration.
	path, root := openFrozenSessionFixture(t, "schema_v61.sql")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(*sql.Tx) error{migrateV61ToV62, migrateV62ToV63, migrateV63ToV64} {
		if err = step(tx); err != nil {
			_ = tx.Rollback()
			_ = db.Close()
			t.Fatal(err)
		}
	}
	const original = `{ "required_engine":"engine", "task_spec":{"number":9007199254740993} }`
	if _, err = tx.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,lease_expires_at,admission_key,admission_digest,run_id,dispatched_at,placement,run_attempt) VALUES('retained-row','retained-task',?,'leased','owner',1,?,'retained-key','original-digest','retained-run','2026-10-29T00:00:00.000000000Z','pool',1)`, []byte(original), time.Now().UTC().Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(`UPDATE _weft_meta SET value='64' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	var raw []byte
	var digest string
	var version sql.NullInt64
	if err = s.DB().QueryRow(`SELECT task_spec,admission_digest,grant_run_contract_version FROM task_queue WHERE id='retained-row'`).Scan(&raw, &digest, &version); err != nil {
		t.Fatal(err)
	}
	if string(raw) != original || digest != "original-digest" || version.Valid {
		t.Fatal("migration changed retained bytes/digest or enriched grant")
	}
	run, err := readQueueRun(t.Context(), s.DB(), executor.LeaseRef{Token: "retained-row", Generation: "1"})
	if err != nil || run.ProviderAdmissionKey != "" {
		t.Fatal("pre-upgrade representation enriched", err)
	}
	b, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["provider_admission_key"]; ok {
		t.Fatal("pre-upgrade key emitted")
	}
}

func TestProviderAdmissionKeyNullableRead(t *testing.T) {
	for _, version := range []int{0, 1, 2} {
		for _, key := range []any{nil, ""} {
			s := newTestStore(t)
			leaser := NewSQLiteTaskLeaser(s.DB(), "owner", []string{"engine"})
			if err := leaser.Enqueue(t.Context(), runQueueInput()); err != nil {
				t.Fatal(err)
			}
			requested := version
			if requested == 0 {
				requested = 1
			}
			grant, err := leaser.LeaseTaskPreparedVersion(t.Context(), s, requested, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			var recorded any = version
			if version == 0 {
				recorded = nil
			}
			if _, err = s.DB().Exec(`UPDATE task_queue SET admission_key=?,grant_run_contract_version=? WHERE id=?`, key, recorded, grant.RowID); err != nil {
				t.Fatal(err)
			}
			run, err := readQueueRun(t.Context(), s.DB(), grant.Run.Lease)
			if version == 2 {
				var missing *executor.MissingProviderAdmissionKeyError
				if !errors.As(err, &missing) {
					t.Fatalf("v2 missing key must be typed, key=%v: %v", key, err)
				}
			} else if err != nil || !run.Equal(grant.Run) {
				t.Fatalf("legacy readable binding changed, version=%d key=%v: %v", version, key, err)
			}
		}
	}
}
