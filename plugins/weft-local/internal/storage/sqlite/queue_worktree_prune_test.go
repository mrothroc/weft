package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

func pruneQueueFixture(t *testing.T) (*SQLiteStore, executor.WorktreeRecord, time.Time) {
	t.Helper()
	s := newTestStore(t)
	root, err := executor.CanonicalWorktreePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "other-owner", root, []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "prune-task", ProjectRoot: root, RawPayload: []byte(`{"required_engine":"codex"}`)}); err != nil {
		t.Fatal(err)
	}
	var token string
	if err := s.DB().QueryRow(`SELECT id FROM task_queue`).Scan(&token); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
	r := executor.WorktreeRecord{Version: 2, WorkspaceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RootDir: filepath.Join(root, "tree"), SourceRoot: root, LeaseToken: token, LeaseGeneration: "1", TaskID: "prune-task", State: "allocating", HeartbeatInterval: time.Second, LastRenewalServerTime: now.Add(-3 * time.Second), RecoveryDisposition: executor.WorktreeUnpublished}
	if _, err := s.DB().Exec(`UPDATE task_queue SET status='leased',leased_by='other-owner',lease_generation=1,run_attempt=1,lease_expires_at=?`, timefmt.Format(now.Add(-time.Second))); err != nil {
		t.Fatal(err)
	}
	return s, r, now
}
func TestWorktreePruneEligibility(t *testing.T) {
	for _, name := range []string{"absent", "live-other-owner", "expired-idle", "recent", "exact-2H", "null-terminal", "null-reaped", "unknown-expiry", "null-released", "unsettled", "generation-live", "outside-root", "other-task", "checkpoint", "outbox", "outbox-corrupt", "resolved-inspection", "missing-resolution", "future-anchor", "invalid-generation"} {
		t.Run(name, func(t *testing.T) {
			s, r, now := pruneQueueFixture(t)
			want := false
			resolved := false
			switch name {
			case "absent":
				_, err := s.DB().Exec(`DELETE FROM task_queue`)
				if err != nil {
					t.Fatal(err)
				}
				want = true
			case "live-other-owner":
				_, err := s.DB().Exec(`UPDATE task_queue SET lease_expires_at=?`, timefmt.Format(now.Add(time.Minute)))
				if err != nil {
					t.Fatal(err)
				}
				r.RecoveryDisposition = executor.WorktreeCleanupReady
			case "expired-idle":
				want = true
			case "recent":
				r.LastRenewalServerTime = now.Add(-time.Second)
			case "exact-2H":
				r.LastRenewalServerTime = now.Add(-2 * time.Second)
			case "null-terminal", "null-reaped", "null-released":
				want = true
				_, err := s.DB().Exec(`UPDATE task_queue SET status='failed',lease_expires_at=NULL`)
				if err != nil {
					t.Fatal(err)
				}
				if name == "null-released" {
					r.State = "ready"
					r.RecoveryDisposition = executor.WorktreeCleanupReady
					want = true
				}
			case "unknown-expiry":
				_, err := s.DB().Exec(`UPDATE task_queue SET lease_expires_at='invalid'`)
				if err != nil {
					t.Fatal(err)
				}
			case "unsettled":
				r.State = "ready"
				r.RecoveryDisposition = executor.WorktreeRecoveryUnsettled
			case "generation-live":
				want = true
				_, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=2,lease_expires_at=?`, timefmt.Format(now.Add(time.Minute)))
				if err != nil {
					t.Fatal(err)
				}
			case "outside-root":
				_, err := s.DB().Exec(`UPDATE task_queue SET project_root='/another'`)
				if err != nil {
					t.Fatal(err)
				}
			case "other-task":
				_, err := s.DB().Exec(`UPDATE task_queue SET task_id='another'`)
				if err != nil {
					t.Fatal(err)
				}
			case "checkpoint":
				cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: "another-task", LeaseToken: "another-token", WorkspacePath: r.RootDir})
				if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
			case "outbox", "outbox-corrupt":
				raw := fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, r.RootDir)
				if name == "outbox-corrupt" {
					raw = "corrupt"
				}
				_, err := s.DB().Exec(`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at) VALUES('pause',?,?,1,?,?)`, r.TaskID, r.SourceRoot, raw, timefmt.Format(now))
				if err != nil {
					t.Fatal(err)
				}
			case "resolved-inspection", "missing-resolution":
				r.State = "ready"
				r.RecoveryDisposition = executor.WorktreeInspectionOnly
				resolved = name == "resolved-inspection"
				want = resolved
			case "future-anchor":
				r.LastRenewalServerTime = now.Add(time.Second)
			case "invalid-generation":
				r.LeaseGeneration = "opaque-invalid"
			}
			calls := 0
			reason, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return resolved, nil }, func(context.Context) error { calls++; return nil })
			if name == "live-other-owner" && reason != "live-lease" {
				t.Fatalf("owner-agnostic liveness not reported: %s", reason)
			}
			if err != nil || removed != want || calls != boolCount(want) {
				t.Fatalf("%s: reason=%s removed=%v calls=%d err=%v", name, reason, removed, calls, err)
			}
		})
	}
}
func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestWorktreePruneRefusesIncompleteEffectCustody(t *testing.T) {
	s, record, now := pruneQueueFixture(t)
	record.State = "ready"
	record.RecoveryDisposition = executor.WorktreeInspectionOnly
	if _, err := s.DB().Exec(`UPDATE task_queue SET external_effect_recovery_state='held',
		external_effect_recovery_grant='{}'`); err != nil {
		t.Fatal(err)
	}
	reason, removed, err := PruneWorktree(t.Context(), s, record, record.SourceRoot, now, func(context.Context) (bool, error) {
		return true, nil
	}, func(context.Context) error {
		t.Error("removal ran without a complete provider custody identity")
		return nil
	})
	if err != nil || removed || reason != "external-effect-hold" {
		t.Fatalf("incomplete custody allowed removal: removed=%t reason=%q err=%v", removed, reason, err)
	}
}
func TestWorktreePruneEmptyRootRefused(t *testing.T) {
	s, r, now := pruneQueueFixture(t)
	_, removed, err := PruneWorktree(t.Context(), s, r, "", now, func(context.Context) (bool, error) { return true, nil }, func(context.Context) error { t.Error("empty-root removal reached"); return nil })
	if err == nil || removed {
		t.Fatalf("empty-root prune=%v,%v", removed, err)
	}
}
func TestWorktreePruneTransactionHoldsThroughRemoval(t *testing.T) {
	s, r, now := pruneQueueFixture(t)
	r.State = "ready"
	r.RecoveryDisposition = executor.WorktreeCleanupReady
	contender, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = contender.Close() }()
	completed := make(chan error, 1)
	_, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error {
		started := make(chan struct{})
		go func() {
			close(started)
			_, err := contender.DB().Exec(`UPDATE task_queue SET lease_generation=2,leased_by='new-owner',lease_expires_at=? WHERE id=?`, timefmt.Format(now.Add(time.Minute)), r.LeaseToken)
			completed <- err
		}()
		<-started
		select {
		case err := <-completed:
			return fmt.Errorf("reacquisition committed before removal transaction ended: %v", err)
		case <-time.After(150 * time.Millisecond):
			return nil
		}
	})
	if err != nil || !removed {
		t.Fatalf("transaction-held removal=%v,%v", removed, err)
	}
	select {
	case err := <-completed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("reacquisition did not unblock after commit")
	}
}
func TestWorktreePruneRechecksReacquiredGeneration(t *testing.T) {
	s, r, now := pruneQueueFixture(t)
	// Published records retain strict Q1 checks across a reacquired generation.
	r.State = "ready"
	r.RecoveryDisposition = executor.WorktreeCleanupReady
	contender, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = contender.Close() }()
	tx, err := contender.DB().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE task_queue SET lease_generation=2,lease_expires_at=? WHERE id=?`, timefmt.Format(now.Add(time.Minute)), r.LeaseToken); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error { return errors.New("stale generation removed") })
		if removed && err == nil {
			err = errors.New("stale generation removed")
		}
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("prune bypassed writer reservation: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("prune failed to finish after reacquisition commit")
	}
}

func TestWorktreePruneBadRecoveryRowsAreTaskScoped(t *testing.T) {
	for _, kind := range []string{"checkpoint-empty", "checkpoint-unresolvable", "outbox-malformed", "outbox-unresolvable"} {
		for _, same := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/same=%v", kind, same), func(t *testing.T) {
				s, r, now := pruneQueueFixture(t)
				task := "unrelated"
				if same {
					task = r.TaskID
				}
				bad := ""
				if strings.Contains(kind, "unresolvable") {
					bad = filepath.Join(t.TempDir(), "loop")
					if err := os.Symlink(bad, bad); err != nil {
						t.Skip(err)
					}
				}
				if strings.HasPrefix(kind, "checkpoint") {
					cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: task, LeaseToken: "other", WorkspacePath: bad})
					if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
						t.Fatal(err)
					}
				} else {
					raw := "broken-json"
					if bad != "" {
						raw = fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, bad)
					}
					if _, err := s.DB().Exec(`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at) VALUES('bad',?,?,1,?,?)`, task, r.SourceRoot, raw, timefmt.Format(now)); err != nil {
						t.Fatal(err)
					}
				}
				_, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error { return nil })
				if err != nil || removed == same {
					t.Fatalf("same task=%v removed=%v err=%v", same, removed, err)
				}
			})
		}
	}
}

func TestWorktreePruneUnpublishedTerminalAndGenerations(t *testing.T) {
	for _, name := range []string{"terminal", "different-live-generation", "same-live-generation", "published-terminal"} {
		t.Run(name, func(t *testing.T) {
			s, r, now := pruneQueueFixture(t)
			want := true
			switch name {
			case "terminal", "published-terminal":
				if _, err := s.DB().Exec(`UPDATE task_queue SET status='failed',lease_expires_at=NULL`); err != nil {
					t.Fatal(err)
				}
				if name == "published-terminal" {
					r.State = "ready"
					r.RecoveryDisposition = executor.WorktreeRecoveryUnsettled
					want = false
				}
			case "different-live-generation", "same-live-generation":
				gen := 2
				if name == "same-live-generation" {
					gen = 1
					want = false
				}
				if _, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=?,lease_expires_at=?`, gen, timefmt.Format(now.Add(time.Minute))); err != nil {
					t.Fatal(err)
				}
			}
			_, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error { return nil })
			if err != nil || removed != want {
				t.Fatalf("%s removed=%v want=%v err=%v", name, removed, want, err)
			}
		})
	}
}

func TestWorktreePruneRecoveryReferencesCanonicalRoot(t *testing.T) {
	for _, kind := range []string{"checkpoint", "outbox"} {
		t.Run(kind, func(t *testing.T) {
			s, r, now := pruneQueueFixture(t)
			actual := r.RootDir
			alias := filepath.Join(t.TempDir(), "alias")
			if err := os.Symlink(filepath.Dir(actual), alias); err != nil {
				t.Skip(err)
			}
			r.RootDir = filepath.Join(alias, "tree")
			if kind == "checkpoint" {
				cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: r.TaskID, LeaseToken: r.LeaseToken, WorkspacePath: actual})
				if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
			} else {
				raw := fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, actual)
				if _, err := s.DB().Exec(`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at) VALUES('canonical',?,?,1,?,?)`, r.TaskID, r.SourceRoot, raw, timefmt.Format(now)); err != nil {
					t.Fatal(err)
				}
			}
			_, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error { return nil })
			if err != nil || removed {
				t.Fatalf("same canonical root not held: removed=%v err=%v", removed, err)
			}
		})
	}
}

// NULL is not an expired deadline; this nonterminal allocation has no release proof.
func TestWorktreePruneNullNonterminalRetained(t *testing.T) {
	s, record, now := pruneQueueFixture(t)
	if _, err := s.DB().Exec(`UPDATE task_queue SET status='pending',lease_expires_at=NULL`); err != nil {
		t.Fatal(err)
	}
	calls := 0
	reason, removed, err := PruneWorktree(t.Context(), s, record, record.SourceRoot, now, func(context.Context) (bool, error) { return false, nil }, func(context.Context) error { calls++; return nil })
	if err != nil || removed || calls != 0 || reason != "not-expired-and-idle" {
		t.Fatalf("NULL nonterminal root: reason=%s removed=%v calls=%d err=%v", reason, removed, calls, err)
	}
}
