package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type effectRecordTestEngine struct{}

func TestManagedGrantCapturesRuntimeLocator(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	base := t.TempDir()
	l.ConfigureExternalEffectRuntimeLocator(base)
	if err := l.Enqueue(ctx, runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(WithProcessRecoverySelection(ctx, recoveryTestHost()))
	if err != nil {
		t.Fatal(err)
	}
	var locator string
	if err := s.DB().QueryRow("SELECT COALESCE(external_effect_recovery_runtime_locator,'') FROM task_queue WHERE id=?", grant.RowID).Scan(&locator); err != nil {
		t.Fatal(err)
	}
	if locator != base {
		t.Fatal("managed grant did not capture the registered runtime locator")
	}
}

func TestConfirmedRecoveryEscalationHoldsExactGrant(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	task := sessionTask(t, s)
	setTaskStatusForTest(t, s, task.ID, model.TaskStatusInProgress)
	task, err := s.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", s.projectRoot, []string{"engine"})
	input := runQueueInput()
	input.TaskID, input.ProjectRoot = task.ID, s.projectRoot
	if err := l.Enqueue(ctx, input); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, pending, err := storage.FreezeEscalationIntent(task.ID, s.projectRoot, "pause", executor.EscalationEvent{
		TaskID: task.ID, Reason: "EXTERNAL_EFFECT_RECOVERY_REQUIRED",
		Metadata: map[string]string{"external_effect_reason": "evidence_write_failed"},
	}, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: task.ID, Run: grant.Run, Lease: grant.Run.Lease})
	err = l.WithLeaseMutation(bound, s, false, func(ctx context.Context, tx storage.Store) error {
		_, err := tx.(storage.EscalationPauseStore).PauseForEscalation(ctx, task.ID, auditedPatch{
			status: model.TaskStatusEscalated, expected: &task.UpdatedAt,
		}, pending)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var status, state, reason, generation string
	if err := s.DB().QueryRow(`SELECT status,external_effect_recovery_state,
		COALESCE(external_effect_recovery_reason,''),lease_generation FROM task_queue WHERE id=?`, grant.RowID).
		Scan(&status, &state, &reason, &generation); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || state != "held" || reason != "evidence_write_failed" || generation != grant.LeaseGeneration {
		t.Fatalf("confirmed recovery escalation did not hold the exact grant: %q %q %q", status, state, reason)
	}
}

func (effectRecordTestEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}

func TestEffectRecoveryClassifiesManagedRecord(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"unstarted", "pre_entry_verified"}, {"recovery_cause", "evidence_write_failed"}, {"post_invocation", "engine_observation_recorded"},
		{"foreign_origin", "runtime_origin_mismatch"}, {"missing_locator", "runtime_locator_missing"},
		{"inaccessible_locator", "runtime_locator_unavailable"}, {"writer_lock", "record_lock_timeout"},
		{"slow_host", "runtime_origin_probe_timeout"},
		{"launch_pending", "launch_evidence_unsettled"}, {"launch_not_started", "pre_entry_verified"},
		{"provider_discard", "runtime_locator_missing"}, {"terminal_discard", ""},
		{"historical_unstarted", "pre_entry_verified"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			source := t.TempDir()
			gitfixture.Init(t, source, gitfixture.InitOptions{Files: map[string]string{"tracked": "content"}})
			canonical, err := executor.CanonicalWorktreePath(source)
			if err != nil {
				t.Fatal(err)
			}
			source = filepath.FromSlash(canonical)
			rawBase := filepath.Join(t.TempDir(), "managed")
			canonical, err = executor.CanonicalWorktreePath(rawBase)
			if err != nil {
				t.Fatal(err)
			}
			base := filepath.FromSlash(canonical)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", source, []string{"engine"})
			l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
			if strings.HasPrefix(tc.name, "launch_") {
				if err := l.ConfigureProcessDrainPolicy("local", 1); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Now().UTC()
			if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			input := runQueueInput()
			input.TaskID = sessionTask(t, s).ID
			input.ProjectRoot = source
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			host := recoveryTestHost()
			grant, err := l.LeaseTask(WithProcessRecoverySelection(ctx, host))
			if err != nil {
				t.Fatal(err)
			}
			p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: source, BaseDir: base,
				Lease: &executor.ManagedWorktreeLease{Ref: grant.Run.Lease, HeartbeatInterval: time.Second, ServerTime: now}})
			if err != nil {
				t.Fatal(err)
			}
			ws, err := p.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: grant.TaskID, RepoURL: source, Lease: grant.Run.Lease})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
			lease := executor.TaskLease{TaskID: grant.TaskID, LeaseToken: grant.LeaseToken, LeaseGeneration: grant.LeaseGeneration, Run: grant.Run}
			binding := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: "execution", Run: grant.Run, Lease: grant.Run.Lease}
			bound := executor.WithLeaseBinding(ctx, binding)
			if tc.name == "recovery_cause" {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var record map[string]json.RawMessage
				if err := json.Unmarshal(raw, &record); err != nil {
					t.Fatal(err)
				}
				record["recovery_cause"] = json.RawMessage(`"evidence_write_failed"`)
				raw, err = json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "post_invocation" {
				bound = executor.WithManagedEntryCheck(bound, context.Cause)
				if _, err := executor.ExecuteObserved(bound, bound, effectRecordTestEngine{}, lease, ws, executor.ExternalEffectInvocation{Required: true}); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(tc.name, "launch_") {
				record := daemonproto.WorkerProcessRecordParams{Version: 1, Host: host, Binding: binding,
					Record: daemonproto.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"}}
				h := storage.ProcessHold{QueueID: grant.RowID, WorkerID: "holder", Root: source}
				recoveryTestRecord(t, s, h, record)
				if tc.name == "launch_not_started" {
					outages := uint64(0)
					record.Record = daemonproto.ProcessLaunchRecord{Nonce: "launch", Phase: "finished",
						Uncertainty: "none", OutageCount: &outages,
						Evidence: &execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}}
					recoveryTestRecord(t, s, h, record)
				}
			}
			var locator any = base
			if tc.name == "missing_locator" || tc.name == "provider_discard" {
				locator = nil
			}
			if tc.name == "inaccessible_locator" {
				locator = filepath.Join(base, "missing")
			}
			if _, err := s.DB().Exec("UPDATE task_queue SET external_effect_recovery_runtime_locator=? WHERE id=?", locator, grant.RowID); err != nil {
				t.Fatal(err)
			}
			if tc.name == "foreign_origin" {
				host.ScopeID = strings.Repeat("c", 64)
			}
			if tc.name == "historical_unstarted" {
				if _, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "holder", TaskID: grant.TaskID, RepoRoot: source, ExecutionSource: "daemon.worker", Metadata: map[string]string{
					"lease_queue_row_id": grant.RowID, "lease_id": worker.LeaseID(grant.Run.Lease),
					"lease_generation": grant.LeaseGeneration, "lease_worker_id": "holder", "lease_root": source,
					"run_id": grant.Run.RunID, "run_attempt": strconv.FormatUint(grant.Run.Attempt, 10),
				}}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.DB().Exec("UPDATE task_queue SET status='pending',lease_expires_at=NULL,lease_generation=lease_generation+1 WHERE id=?", grant.RowID); err != nil {
					t.Fatal(err)
				}
			}
			probeCalls := 0
			l.effectRecoveryHost = func(ctx context.Context) (daemonproto.ProcessHostIdentity, error) {
				probeCalls++
				if tc.name == "slow_host" {
					<-ctx.Done()
					return daemonproto.ProcessHostIdentity{}, ctx.Err()
				}
				return host, nil
			}
			if tc.name == "terminal_discard" {
				if err := l.UpdateStatus(ctx, grant.LeaseToken, queueStatusCompleted); err != nil {
					t.Fatal(err)
				}
				assertEffectRecordPrune(t, s, p, ws, base, source, now, true)
				return
			}
			var finishWriter func()
			if tc.name == "writer_lock" {
				reached := make(chan struct{})
				release := make(chan struct{})
				finished := make(chan error, 1)
				bound = executor.WithManagedEntryCheck(bound, func(context.Context) error {
					close(reached)
					<-release
					return errors.New("fixture stopped before pending commit")
				})
				go func() {
					_, err := executor.ExecuteObserved(bound, bound, effectRecordTestEngine{}, lease, ws, executor.ExternalEffectInvocation{Required: true})
					finished <- err
				}()
				finishWriter = sync.OnceFunc(func() {
					close(release)
					if err := <-finished; err == nil {
						t.Error("fixture writer committed entry")
					}
				})
				defer finishWriter()
				select {
				case <-reached:
				case <-time.After(5 * time.Second):
					t.Fatal("fixture writer did not take the record lock")
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			next, err := l.LeaseTask(ctx)
			if tc.name == "unstarted" || tc.name == "historical_unstarted" {
				if err != nil || next == nil || next.Run.Attempt != grant.Run.Attempt+1 {
					t.Fatalf("verified pre-entry record did not admit the successor: %v", err)
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var closed struct {
					EntryClosed bool `json:"entry_closed"`
				}
				if err := json.Unmarshal(raw, &closed); err != nil || !closed.EntryClosed {
					t.Fatalf("pre-entry grant was reissued without closing old entry: %v", err)
				}
				return
			}
			if next != nil || !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("recovery hold admitted a replacement: %v", err)
			}
			var state, reason string
			if err := s.DB().QueryRow("SELECT external_effect_recovery_state,COALESCE(external_effect_recovery_reason,'') FROM task_queue WHERE id=?", grant.RowID).Scan(&state, &reason); err != nil {
				t.Fatal(err)
			}
			if tc.name == "launch_not_started" {
				if state != "pre_entry_verified" || reason != "" {
					t.Fatalf("definitive NotStarted did not resolve pending evidence: %q %q", state, reason)
				}
				return // Independent process capacity still holds allocation.
			}
			if state != "held" || reason != tc.want {
				t.Fatalf("record classification = %q %q, want held %q", state, reason, tc.want)
			}
			if tc.name == "slow_host" {
				again, err := l.LeaseTask(ctx)
				if again != nil || !errors.Is(err, ErrQueueEmpty) || probeCalls != 1 {
					t.Fatalf("held grant was probed again: count=%d, err=%v", probeCalls, err)
				}
			}
			if tc.name == "writer_lock" || tc.name == "foreign_origin" {
				after, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("unreadable hold changed the original record: %v", err)
				}
			}
			history, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: grant.TaskID})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(history, func(entry model.StatusTransition) bool {
				return entry.Reason == "external-effect recovery: "+tc.want
			}) {
				t.Fatal("classification did not commit matching status history")
			}
			if finishWriter != nil {
				finishWriter()
				var sequence int
				var database, storePath string
				if err := s.DB().QueryRow("PRAGMA database_list").Scan(&sequence, &database, &storePath); err != nil {
					t.Fatal(err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := New(storePath, s.projectRoot, false)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = reopened.Close() }()
				retry := NewSQLiteTaskLeaserWithProjectRoot(reopened.DB(), "replacement", source, []string{"engine"})
				next, err := retry.LeaseTask(ctx)
				assertEffectExpiryHeld(t, reopened, grant, next, err)
				var savedReason string
				if err := reopened.DB().QueryRow("SELECT external_effect_recovery_reason FROM task_queue WHERE id=?", grant.RowID).Scan(&savedReason); err != nil || savedReason != tc.want {
					t.Fatalf("restart lost the lock-timeout reason: %v", err)
				}
			}
			if tc.name == "provider_discard" {
				assertEffectRecordPrune(t, s, p, ws, base, source, now, false)
			}
			if tc.name == "launch_pending" {
				record := effectRecordForDiscard(t, path)
				if !record.EntryClosed {
					t.Fatal("classification held the grant without first closing the legacy writer")
				}
				if _, err := executor.InspectManagedWorktreeDiscard(ctx, record); err == nil {
					t.Fatal("retirement closure followed by a hold allowed discard")
				}
			}
		})
	}
}

func TestVerifiedPreEntryRequeuePrunesPreviousAttempts(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	source := t.TempDir()
	gitfixture.Init(t, source, gitfixture.InitOptions{Files: map[string]string{"tracked": "content"}})
	canonical, err := executor.CanonicalWorktreePath(source)
	if err != nil {
		t.Fatal(err)
	}
	source = filepath.FromSlash(canonical)
	canonical, err = executor.CanonicalWorktreePath(filepath.Join(t.TempDir(), "managed"))
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.FromSlash(canonical)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", source, []string{"engine"})
	l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	l.ConfigureExternalEffectRuntimeLocator(base)
	now := time.Now().UTC().Truncate(time.Second)
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	host := recoveryTestHost()
	l.effectRecoveryHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
	input := runQueueInput()
	input.TaskID, input.ProjectRoot = sessionTask(t, s).ID, source
	if err := l.Enqueue(ctx, input); err != nil {
		t.Fatal(err)
	}
	selection := WithProcessRecoverySelection(ctx, host)
	grant, err := l.LeaseTask(selection)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: source, BaseDir: base,
			Lease: &executor.ManagedWorktreeLease{Ref: grant.Run.Lease, HeartbeatInterval: time.Second, ServerTime: now}})
		if err != nil {
			t.Fatal(err)
		}
		ws, err := p.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: grant.TaskID, RepoURL: source, Lease: grant.Run.Lease})
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		next, err := l.LeaseTask(selection)
		if err != nil || next == nil || next.RowID != grant.RowID || next.Run.RunID != grant.Run.RunID || next.Run.Attempt != grant.Run.Attempt+1 {
			t.Fatalf("attempt did not requeue the same execution: %v", err)
		}
		record := effectRecordForDiscard(t, filepath.Join(filepath.Dir(ws.RootDir), "record.json"))
		if !record.EntryClosed {
			t.Fatal("retirement left old entry open")
		}
		ref, ok := record.LeaseReference()
		if !ok || ref != grant.Run.Lease || record.OwnerVerifiedPreEntry == nil || *record.OwnerVerifiedPreEntry != ref {
			t.Fatal("provider proof did not travel with the original grant")
		}
		foreign := ref
		foreign.Generation = next.LeaseGeneration
		for _, proof := range []*executor.LeaseRef{nil, &foreign} {
			candidate := record
			candidate.OwnerVerifiedPreEntry = proof
			reason, removed, err := PruneWorktree(ctx, s, candidate, source, now, func(context.Context) (bool, error) {
				return true, nil
			}, func(context.Context) error {
				t.Fatal("prune reached removal without exact owner proof")
				return nil
			})
			if err != nil || removed || reason != "external-effect-hold" {
				t.Fatalf("prune admitted a closed record without exact owner proof: %s %v", reason, err)
			}
		}
		result, err := executor.InspectManagedWorktreeDiscard(ctx, record)
		if err != nil {
			t.Fatalf("verified original grant refused discard after re-grant: %v", err)
		}
		reason, removed, err := PruneWorktree(ctx, s, record, source, now, func(context.Context) (bool, error) {
			return false, nil // No independent release receipt is needed for a proved pre-entry grant.
		}, func(ctx context.Context) error {
			return executor.RemoveManagedWorktreeTree(ctx, base, record, result)
		})
		if err != nil || !removed {
			t.Fatalf("verified original grant refused prune after re-grant: %s %v", reason, err)
		}
		if err := executor.FinalizeManagedWorktree(ctx, base, record); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Dir(ws.RootDir)); !os.IsNotExist(err) {
			t.Fatalf("closed workspace accumulated after pruning: %v", err)
		}
		// #nosec G204 -- Git executable and operation are fixed; the repository is the private test fixture.
		refs, err := exec.CommandContext(ctx, "git", "-C", source, "for-each-ref", "--format=%(refname)", "refs/heads/"+record.Branch).Output()
		if err != nil || len(refs) != 0 {
			t.Fatalf("closed workspace branch accumulated after pruning: %v", err)
		}
		grant = next
	}
}

func effectRecordForDiscard(t *testing.T, path string) executor.WorktreeRecord {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record executor.WorktreeRecord
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func assertEffectRecordPrune(t *testing.T, s *SQLiteStore, p executor.Provisioner, ws *executor.Workspace, base, source string, now time.Time, wantRemoval bool) {
	t.Helper()
	ctx := t.Context()
	if err := p.(executor.WorkspaceDispositionRecorder).RecordWorkspaceDisposition(ctx, ws, executor.WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(filepath.Dir(ws.RootDir), "record.json")
	record := effectRecordForDiscard(t, path)
	result, err := executor.InspectManagedWorktreeDiscard(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	reason, removed, err := PruneWorktree(ctx, s, record, source, now, func(context.Context) (bool, error) {
		return true, nil
	}, func(ctx context.Context) error {
		calls++
		return executor.RemoveManagedWorktreeTree(ctx, base, record, result)
	})
	if err != nil || removed != wantRemoval || calls != boolCount(wantRemoval) {
		t.Fatalf("provider discard removed=%t calls=%d reason=%q err=%v", removed, calls, reason, err)
	}
	if !wantRemoval {
		for _, retained := range []string{record.RootDir, path} {
			if _, err := os.Stat(retained); err != nil {
				t.Fatal("provider hold lost retained material")
			}
		}
		if err := exec.CommandContext(ctx, "git", "-C", source, "show-ref", "--verify", "refs/heads/"+record.Branch).Run(); err != nil {
			t.Fatal("provider hold lost the retained branch")
		}
	}
}
