package pluginserver

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestSchedulerRecoveryHoldsExpiredTmpdirRun pins the scheduler recovery
// owner's tmpdir arm. A killed scheduler-dispatched tmpdir run is held in the
// shared tmpdir held shape under its recorded allocation instead of returning
// to pending, so its retained work is not re-run; a project-root run keeps the
// re-dispatch path.
func TestSchedulerRecoveryHoldsExpiredTmpdirRun(t *testing.T) {
	for _, tc := range []struct {
		kind       string
		wantStatus string
		wantState  string
	}{
		{daemonproto.ExternalEffectWorkspaceTmpdir, "leased", "held"},
		{daemonproto.ExternalEffectWorkspaceProject, "pending", "out_of_scope"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f, _, _, lease, selected := schedulerAcceptedWorkerWithKind(t, tc.kind, false)
			if _, err := f.store.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), lease.LeaseToken); err != nil {
				t.Fatal(err)
			}
			before, err := f.store.GetTask(t.Context(), lease.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			r := schedulerProjectionRegistry(t, f)
			raw, _ := json.Marshal(daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1})
			if _, err := r.HandleRequest(t.Context(), "first-pass", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw); err != nil {
				t.Fatal(err)
			}
			var status, state, owner string
			var reason, locator, saved sql.NullString
			var generation int64
			if err := f.store.DB().QueryRow(`SELECT status, external_effect_recovery_state, external_effect_recovery_reason,
				external_effect_recovery_runtime_locator, external_effect_recovery_grant, lease_generation, COALESCE(leased_by,'')
				FROM task_queue WHERE run_id=?`, lease.Run.RunID).Scan(&status, &state, &reason, &locator, &saved, &generation, &owner); err != nil {
				t.Fatal(err)
			}
			original, err := strconv.ParseInt(lease.LeaseGeneration, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			if status != tc.wantStatus || state != tc.wantState || generation != original+1 {
				t.Fatalf("scheduler recovery of an expired %s run: status=%s state=%s generation=%d, want %s/%s/%d",
					tc.kind, status, state, generation, tc.wantStatus, tc.wantState, original+1)
			}
			if tc.kind != daemonproto.ExternalEffectWorkspaceTmpdir {
				return
			}
			var grant struct {
				QueueID, Owner string
				Generation     int64
				RuntimeLocator *string
			}
			if err := json.Unmarshal([]byte(saved.String), &grant); err != nil {
				t.Fatal(err)
			}
			if reason.String != "tmpdir_uncovered_changes" || grant.QueueID != lease.LeaseToken || grant.Owner != owner ||
				grant.Generation != original || grant.RuntimeLocator == nil || !locator.Valid || *grant.RuntimeLocator != locator.String {
				t.Fatalf("held run lost its original grant or recorded allocation: reason=%s grant=%+v locator=%+v", reason.String, grant, locator)
			}
			// The task keeps its claim and status for the operator's recovery.
			f.assertLifecycle(t, lease.TaskID, before.Status, before.ClaimedBy)
			assertHeldRunCustody(t, f, lease, owner, original)
		})
	}
}

// assertHeldRunCustody pins the custody a held run leaves for its operator
// discard: the claim is the grant owner's, a completion lock (if any) names the
// held row at its original generation, and exactly one active work session
// names that row and generation.
func assertHeldRunCustody(t *testing.T, f *redispatchFixture, lease daemonproto.WorkerLeaseResult, owner string, generation int64) {
	t.Helper()
	ctx := t.Context()
	task, err := f.store.GetTask(ctx, lease.TaskID)
	if err != nil || task.ClaimedBy != owner {
		t.Fatalf("held run's claim = %q, want the grant owner %q: %v", task.ClaimedBy, owner, err)
	}
	var lock *sqlite.CompletionLock
	if err = f.store.WithTx(ctx, func(tx storage.Store) error {
		var err error
		lock, err = sqlite.ReadCompletionLock(ctx, tx, lease.TaskID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if lock != nil && (lock.QueueID != lease.LeaseToken || lock.Generation != generation || lock.LockerID != owner) {
		t.Fatalf("held run's completion lock = %+v, want queue %s generation %d owner %s", *lock, lease.LeaseToken, generation, owner)
	}
	sessions, err := f.store.ListWorkSessions(ctx, storage.WorkSessionFilter{TaskID: lease.TaskID, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	matching := 0
	for _, session := range sessions {
		if session.Status != model.WorkSessionStatusActive {
			continue
		}
		if session.Metadata["lease_queue_row_id"] != lease.LeaseToken || session.Metadata["lease_generation"] != strconv.FormatInt(generation, 10) {
			t.Fatalf("held run left an active session for another grant: %+v", session.Metadata)
		}
		matching++
	}
	if matching != 1 {
		t.Fatalf("held run has %d active sessions naming queue %s generation %d, want exactly 1", matching, lease.LeaseToken, generation)
	}
	t.Logf("held run custody: claim=%s lock=%v sessions=%d", task.ClaimedBy, lock != nil, matching)
}
