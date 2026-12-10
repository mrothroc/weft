package pluginserver

import (
	"database/sql"
	"errors"
	"testing"

	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func testEffectExpiryVariants(t *testing.T, run func(*testing.T, bool)) {
	t.Helper()
	t.Run("unclassified", func(t *testing.T) { run(t, false) })
	t.Run("non_managed", func(t *testing.T) { run(t, true) })
}

func assertEffectHoldReason(t *testing.T, store *sqlite.SQLiteStore, token, want string) {
	t.Helper()
	var state string
	var reason sql.NullString
	err := store.DB().QueryRow("SELECT external_effect_recovery_state,external_effect_recovery_reason FROM task_queue WHERE id=?", token).Scan(&state, &reason)
	if err != nil || state != "held" || !reason.Valid || reason.String != want {
		display := "NULL"
		if reason.Valid {
			display = reason.String
		}
		t.Fatalf("effect custody = %s/%s, want held/%s: %v", state, display, want, err)
	}
}

func fixtureWithoutEffectOrigin(t *testing.T, store *sqlite.SQLiteStore, token string) {
	t.Helper()
	if _, err := store.DB().Exec("UPDATE task_queue SET process_drain_version=0, process_host_json=NULL WHERE id=?", token); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerExternalEffectRecoveryWithoutProcessDrain(t *testing.T) {
	for _, tc := range []struct {
		name, kind, state string
		// heldAfterExpiry: an expired tmpdir grant that reported nothing is
		// held for its retained allocation instead of being re-granted.
		heldAfterExpiry bool
	}{
		{"managed", "managed_worktree", "evidence_required", false},
		{"missing", "", "evidence_required", false},
		{"unknown", "future_kind", "evidence_required", false},
		{"temporary", "tmpdir", "out_of_scope", true},
		{"project_root", "project_root", "out_of_scope", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBindingCharacterizationFixture(t)
			registration := bindingRegisterParams("original", f.rootA)
			if tc.kind != "" {
				registration.Identity.Labels["external_effect_workspace_kind"] = tc.kind
			}
			if tc.kind == "tmpdir" {
				registration.Identity.Labels["external_effect_runtime_locator"] = testTmpdirAllocationRoot()
			}
			f.must(t, hostproto.MethodWorkerRegister, registration)
			f.seed(t)
			lease, err := f.b.ownerLeaser().LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var state string
			if err := f.store.DB().QueryRow("SELECT external_effect_recovery_state FROM task_queue WHERE id=?", lease.LeaseToken).Scan(&state); err != nil || state != tc.state {
				t.Fatalf("initial acquisition state = %q, want %q: %v", state, tc.state, err)
			}
			if _, err := f.store.DB().Exec(`UPDATE task_queue SET lease_expires_at=datetime('now','-1 hour') WHERE id=?`, lease.LeaseToken); err != nil {
				t.Fatal(err)
			}
			replacement := sqlite.NewSQLiteTaskLeaserWithProjectRoot(f.store.DB(), "replacement", f.rootA, registration.Identity.Engines)
			grant, err := replacement.LeaseTask(t.Context())
			if tc.state == "evidence_required" || tc.heldAfterExpiry {
				if grant != nil || !errors.Is(err, sqlite.ErrQueueEmpty) {
					t.Fatalf("undeclared process drain: %s workspace was re-granted: grant present=%t, err=%v", tc.name, grant != nil, err)
				}
			} else if err != nil || grant == nil || grant.RowID != lease.LeaseToken {
				t.Fatalf("non-managed acquisition was not re-granted: grant present=%t, err=%v", grant != nil, err)
			}
			// Reconciliation commits custody for refused replacements. The
			// eligible ones were restamped by the unlabelled direct leaser.
			want := "evidence_required"
			if tc.state == "evidence_required" || tc.heldAfterExpiry {
				wantReason := "runtime_origin_unverified"
				if tc.heldAfterExpiry {
					wantReason = "tmpdir_uncovered_changes"
				}
				want = "held"
				var original, reason string
				if err := f.store.DB().QueryRow(`SELECT json_extract(external_effect_recovery_grant,'$.Generation'),
					external_effect_recovery_reason FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&original, &reason); err != nil {
					t.Fatal(err)
				}
				if original != lease.LeaseGeneration || reason != wantReason {
					t.Fatal("effect hold lost original generation or unreadable origin")
				}
			}
			var processHold bool
			if err := f.store.DB().QueryRow(`SELECT external_effect_recovery_state, process_drain_hold_required
				FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&state, &processHold); err != nil {
				t.Fatal(err)
			}
			if state != want || processHold {
				t.Fatalf("acquisition state = %q, process hold = %t, want %q and no process hold", state, processHold, want)
			}
		})
	}
}
