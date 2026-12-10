package sqlite

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestPreEntryProofCrashWindow(t *testing.T) {
	for _, name := range []string{"task", "taskless", "no_growth", "orphan", "no_decision", "prune"} {
		t.Run(name, func(t *testing.T) {
			source, err := executor.CanonicalWorktreePath(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			base, err := executor.CanonicalWorktreePath(filepath.Join(t.TempDir(), "managed"))
			if err != nil {
				t.Fatal(err)
			}
			gitfixture.Init(t, source, gitfixture.InitOptions{Files: map[string]string{"tracked": "content"}})
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "store.db")
			now := time.Now().UTC().Truncate(time.Second)
			host := recoveryTestHost()
			open := func() (*SQLiteStore, *SQLiteTaskLeaser) {
				s, err := New(path, source, false)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = s.Close() })
				l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", source, []string{"engine"})
				l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
				l.ConfigureExternalEffectRuntimeLocator(base)
				l.effectRecoveryHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
				if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
					t.Fatal(err)
				}
				return s, l
			}
			s, l := open()
			input := runQueueInput()
			input.ProjectRoot = source
			if name != "taskless" {
				input.TaskID = sessionTask(t, s).ID
			}
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			if name == "taskless" {
				// Taskless queue payloads may have no task association after admission.
				if _, err := s.DB().Exec("UPDATE task_queue SET task_id=''"); err != nil {
					t.Fatal(err)
				}
			}
			cycles := 1
			if name == "no_growth" {
				cycles = 3
			}
			for range cycles {
				recordPath := closeUnstartedProofFixture(t, s, l, host, source, base, &now, name != "no_decision")
				record := effectRecordForDiscard(t, recordPath)
				if _, err := executor.InspectManagedWorktreeDiscard(ctx, record); err == nil {
					t.Fatal("closure without a sticky proof admitted discard")
				}
				if name == "taskless" && record.TaskID != "" {
					t.Fatal("managed record unexpectedly carries a task")
				}
				if name == "orphan" {
					assertPreEntryProofCount(t, s, 1)
					if err := os.RemoveAll(filepath.Dir(record.RootDir)); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				s, l = open()
				if name != "no_decision" {
					assertPreEntryProofCount(t, s, 1)
				}
				if name == "prune" {
					_, _, err := PruneWorktree(ctx, s, record, source, now, func(context.Context) (bool, error) { return false, nil },
						func(context.Context) error { t.Fatal("prune removed using a stale snapshot"); return nil })
					if err != nil {
						t.Fatal(err)
					}
				} else if err := l.retireExpiredEffects(ctx, "q.project_root=?", []any{source}); err != nil {
					t.Fatal(err)
				}
				if name != "orphan" {
					record = effectRecordForDiscard(t, recordPath)
					_, discardErr := executor.InspectManagedWorktreeDiscard(ctx, record)
					if name == "no_decision" {
						if record.PreEntryDiscardVerified() || discardErr == nil {
							t.Fatal("uncommitted closure admitted discard")
						}
						return
					}
					if !record.PreEntryDiscardVerified() {
						t.Fatal("reconciliation did not restore the committed pre-entry proof")
					}
					if discardErr != nil {
						t.Fatalf("restored proof refused discard inspection: %v", discardErr)
					}
				}
				assertPreEntryProofCount(t, s, 0)
			}
		})
	}
}

func closeUnstartedProofFixture(t *testing.T, s *SQLiteStore, l *SQLiteTaskLeaser, host daemonproto.ProcessHostIdentity, source, base string, now *time.Time, commit bool) string {
	t.Helper()
	ctx := t.Context()
	grant, err := l.LeaseTask(WithProcessRecoverySelection(ctx, host))
	if err != nil {
		t.Fatal(err)
	}
	ref := grant.Run.Lease
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: source, BaseDir: base,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: *now}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: grant.TaskID, RepoURL: source, Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
	var expiry string
	if err := s.DB().QueryRow("SELECT COALESCE(lease_expires_at,'') FROM task_queue WHERE id=?", grant.RowID).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute + time.Second)
	slot, gap := executor.LockManagedEffectRecovery(ctx, base, source, executor.ManagedEffectRecoveryKey{
		Lease: ref, TaskID: grant.TaskID, RunID: grant.Run.RunID, Attempt: grant.Run.Attempt,
	})
	if slot == nil {
		t.Fatalf("lock managed record: %s", gap)
	}
	defer slot.Close()
	if retired, err := l.retireExpiredEffectGrant(ctx, ref, expiry, ""); err != nil || !retired {
		t.Fatalf("retire original grant: %t, %v", retired, err)
	}
	if reason := slot.AssessRetired(); reason != "" {
		t.Fatalf("close unstarted record: %s", reason)
	}
	if !commit {
		// Keep the closure without a classification candidate or decision.
		if _, err := s.DB().Exec("DELETE FROM task_queue WHERE id=?", grant.RowID); err != nil {
			t.Fatal(err)
		}
		return recordPath
	}
	// Hide only the tree. The closure survives, but the owner field write
	// cannot validate the tree after the database decision commits.
	hidden := ws.RootDir + ".hidden"
	if err := os.Rename(ws.RootDir, hidden); err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := s.DB().QueryRow("SELECT external_effect_recovery_grant FROM task_queue WHERE id=?", grant.RowID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var original effectRetiredGrant
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	decision := ""
	if err := l.classifyRetiredEffect(ctx, original, &decision, slot); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(hidden, ws.RootDir); err != nil {
		t.Fatal(err)
	}
	if state := externalEffectState(t, s, grant.RowID); state != "pre_entry_verified" {
		t.Fatalf("database decision failed to commit: %s", state)
	}
	record := effectRecordForDiscard(t, recordPath)
	if !record.EntryClosed || record.OwnerVerifiedPreEntry != nil {
		t.Fatal("expected a closure without owner verification")
	}
	return recordPath
}

func assertPreEntryProofCount(t *testing.T, s *SQLiteStore, want int) {
	t.Helper()
	var count int
	if err := s.DB().QueryRow("SELECT count(*) FROM external_effect_pre_entry_decisions").Scan(&count); err != nil || count != want {
		t.Fatalf("pre-entry decision rows = %d, want %d, error = %v", count, want, err)
	}
}

func TestExpiredManagedReapCommitsCustodyWithoutPoll(t *testing.T) {
	f := newCompletionFixture(t, "leased", 1)
	if _, err := f.store.DB().Exec("UPDATE task_queue SET external_effect_recovery_state='evidence_required' WHERE id=?", f.old.QueueID); err != nil {
		t.Fatal(err)
	}
	setTaskStatusForTest(t, f.store, f.old.TaskID, model.TaskStatusCompleted)
	if err := f.leaser.reapRowsOutsideWorkStates(t.Context(), "", nil); err != nil {
		t.Fatal(err)
	}
	path, root := f.store.dbPath, f.store.projectRoot
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	var state, reason string
	var generation, original int64
	if err := reopened.DB().QueryRow(`SELECT external_effect_recovery_state,COALESCE(external_effect_recovery_reason,''),
  lease_generation,COALESCE(json_extract(external_effect_recovery_grant,'$.Generation'),0) FROM task_queue WHERE id=?`, f.old.QueueID).
		Scan(&state, &reason, &generation, &original); err != nil {
		t.Fatal(err)
	}
	if state != "held" || reason != "runtime_origin_unverified" || generation != f.old.Generation+1 || original != f.old.Generation {
		t.Fatalf("standalone reap did not decide original grant custody: state=%s reason=%q generation=%d original=%d", state, reason, generation, original)
	}
}
