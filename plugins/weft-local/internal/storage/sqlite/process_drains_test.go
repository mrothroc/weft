package sqlite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func processHoldFixture(t *testing.T) (*SQLiteStore, context.Context, storage.ProcessHold) {
	t.Helper()
	root := t.TempDir()
	s, err := New(filepath.Join(t.TempDir(), "holds.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.DB().Exec("INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) VALUES('queue','task','{}','leased','worker',7,'run',2,'pool',?,1)", root); err != nil {
		t.Fatal(err)
	}
	h := storage.ProcessHold{ID: "hold", Provider: "weft-local", WorkerID: "worker", Root: root, QueueID: "queue", TaskID: "task", RunID: "run", Attempt: 2, ExecutionID: "execution", Lease: executor.LeaseRef{Token: "private-token-canary", Generation: "7"}, MaterialRoot: root, HeldAt: time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC), Drain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}}
	ctx := executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{TaskID: h.TaskID, ExecutionID: h.ExecutionID, Lease: h.Lease, Run: executor.RunBinding{RunID: h.RunID, Attempt: h.Attempt}})
	return s, ctx, h
}
func preserveProcessHold(t *testing.T, s *SQLiteStore, ctx context.Context, h storage.ProcessHold) storage.ProcessHold {
	t.Helper()
	var saved storage.ProcessHold
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		var err error
		saved, err = tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, h)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return saved
}
func TestProcessHoldTransactionFencingAndIdempotency(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	if _, ok := any(s).(storage.ProcessHoldWriter); ok {
		t.Fatal("unscoped store can create custody")
	}
	for _, mutate := range []func(*storage.ProcessHold){
		func(h *storage.ProcessHold) { h.WorkerID = "other" },
		func(h *storage.ProcessHold) { h.Root = "/foreign" },
		func(h *storage.ProcessHold) { h.Attempt++ },
		func(h *storage.ProcessHold) { h.Lease.Generation = "8" },
		func(h *storage.ProcessHold) { h.Lease.Token = "different" },
		func(h *storage.ProcessHold) { h.QueueID = "other" },
	} {
		bad := h
		mutate(&bad)
		err := s.WithTx(ctx, func(tx storage.Store) error {
			_, err := tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, bad)
			return err
		})
		if !errors.Is(err, storage.ErrProcessHoldFence) {
			t.Fatal("accepted unfenced hold", err)
		}
	}
	var saved storage.ProcessHold
	rollback := errors.New("injected rollback")
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		var err error
		saved, err = tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, h)
		if err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if _, err := s.GetProcessHold(ctx, h.ID); !errors.Is(err, storage.ErrProcessHoldNotFound) {
		t.Fatal("failed transaction leaked hold", err)
	}
	saved = preserveProcessHold(t, s, ctx, h)
	again := h
	again.ID = "redelivery"
	again.HeldAt = again.HeldAt.Add(time.Hour)
	if got := preserveProcessHold(t, s, ctx, again); !got.Equal(saved) {
		t.Fatal("redelivery changed immutable debt")
	}
	changed := h
	changed.Drain.Reason = "different evidence"
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, changed)
		return err
	}); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("changed proof accepted", err)
	}
	holds, err := s.ListProcessHolds(ctx)
	if err != nil || len(holds) != 1 {
		t.Fatal("hold duplicated", err)
	}
	if strings.Contains(saved.String(), "private-token-canary") {
		t.Fatal("custody rendering leaked token")
	}
}
func TestProcessHoldRetainsCompleteCheckpointAndAuditConstraints(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	if _, err := s.DB().Exec(`INSERT INTO gate_checkpoints(task_id,lease_token,lease_generation,execution_id,workspace_path,stage_output,created_at,expires_at,command_id,gate_invocations) VALUES('task',?,'7','execution','/retained','{"secret":"checkpoint-canary"}','2026-10-31T12:00:00Z','2099-01-01T00:00:00Z','original-command','[{"invocation_id":"retained-ledger"}]')`, h.Lease.Token); err != nil {
		t.Fatal(err)
	}
	saved := preserveProcessHold(t, s, ctx, h)
	if saved.CheckpointState != "retained" {
		t.Fatal("original checkpoint not captured")
	}
	var row map[string]json.RawMessage
	if err := json.Unmarshal(saved.RetainedCheckpointJSON, &row); err != nil {
		t.Fatal(err)
	}
	for _, column := range processDrainColumns(t, s.DB(), "gate_checkpoints") {
		if _, ok := row[column]; !ok {
			t.Errorf("checkpoint column lost: %s", column)
		}
	}
	if !strings.Contains(string(saved.RetainedCheckpointJSON), "checkpoint-canary") || !strings.Contains(string(saved.RetainedCheckpointJSON), "original-command") || !strings.Contains(string(saved.RetainedCheckpointJSON), "retained-ledger") {
		t.Fatal("checkpoint inspection content lost")
	}
	sum := sha256.Sum256(saved.RetainedCheckpointJSON)
	if saved.RetainedCheckpointDigest != hex.EncodeToString(sum[:]) {
		t.Fatal("checkpoint digest mismatch")
	}
	for _, statement := range []string{
		"UPDATE worker_process_holds SET hold_revision=0",
		"UPDATE worker_process_holds SET capacity_state='operator_released_unproven',release_operation_id='partial'",
		"UPDATE worker_process_holds SET retained_checkpoint_digest=NULL",
		"UPDATE worker_process_holds SET material_state='proven_drained'",
	} {
		if _, err := s.DB().Exec(statement); err == nil {
			t.Fatal("incomplete/contradictory custody accepted")
		}
	}
	if _, err := s.GetProcessHold(ctx, h.ID); err != nil {
		t.Fatal(err)
	}
}
func TestProcessDrainMigrationLeavesPreV70OrphanSessionAndLock(t *testing.T) {
	path, db := processDrainV69DB(t)
	const stamp = "2026-10-31T12:00:00.000000000Z"
	fingerprint := coreworker.LeaseID(executor.LeaseRef{Token: "queue", Generation: "7"})
	for _, statement := range []string{
		"INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','project','" + stamp + "','" + stamp + "')",
		"INSERT INTO tasks(id,project_id,title,created_at,updated_at) VALUES('task','project','task','" + stamp + "','" + stamp + "')",
		"INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,project_root) VALUES('queue','task','{}','failed','worker',7,'run',2,'/project')",
		"INSERT INTO work_sessions(id,agent_id,task_id,repo_root,metadata_json,started_at,created_at,updated_at) VALUES('session','agent','task','/project','{\"lease_worker_id\":\"worker\",\"lease_queue_row_id\":\"queue\",\"lease_generation\":\"7\",\"run_id\":\"run\",\"run_attempt\":\"2\",\"lease_execution_id\":\"execution\",\"lease_root\":\"/project\",\"lease_id\":\"" + fingerprint + "\"}','" + stamp + "','" + stamp + "','" + stamp + "')",
		"PRAGMA foreign_keys=OFF",
		"INSERT INTO task_completion_locks(task_id,locker_id,queue_id,lease_generation,lease_root) VALUES('task','claim-owner','queue',7,'/project')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := New(path, "/project", false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	holds, err := s.ListProcessHolds(context.Background())
	if err != nil || len(holds) != 0 {
		t.Fatal("pre-v70 custody was retroactively enrolled", err)
	}
	var sessions, locks int
	if err := s.DB().QueryRow("SELECT count(*) FROM work_sessions WHERE id='session' AND status='active'").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatal("legacy session altered", err)
	}
	if err := s.DB().QueryRow("SELECT count(*) FROM task_completion_locks WHERE task_id='task' AND queue_id='queue' AND lease_generation=7").Scan(&locks); err != nil || locks != 1 {
		t.Fatal("legacy bound lock altered", err)
	}
	var status string
	if err := s.DB().QueryRow("SELECT status FROM task_queue WHERE id='queue'").Scan(&status); err != nil || status != "failed" {
		t.Fatal("migration restored retired grant", err)
	}
}

func TestProcessHoldDoesNotEnrollPreV70Acquisition(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	if _, err := s.DB().Exec("UPDATE task_queue SET process_drain_hold_required=0"); err != nil {
		t.Fatal(err)
	}
	err := s.WithTx(ctx, func(tx storage.Store) error {
		_, err := tx.(storage.ProcessHoldWriter).PreserveProcessHold(ctx, h)
		return err
	})
	if !errors.Is(err, storage.ErrProcessHoldFence) {
		t.Fatal("legacy acquisition created new hold", err)
	}
}

func TestProcessHoldPublicLeaseReconstructionUsesRetainedFacts(t *testing.T) {
	s, _, h := processHoldFixture(t)
	if _, err := s.DB().Exec(`INSERT INTO gate_checkpoints(task_id,lease_token,lease_generation,execution_id,workspace_path,created_at,expires_at) VALUES('task',?,'7','execution','/retained','2026-10-31T12:00:00Z','2099-01-01T00:00:00Z')`, h.Lease.Token); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	original := h.Lease
	h.Lease.Token = "storage-row-reference"
	if err := recoverMigrationProcessLease(tx, &h, coreworker.LeaseID(original)); err != nil || h.Lease != original {
		t.Fatal("retained public lease was not reconstructed", err)
	}
	if err := recoverMigrationProcessLease(tx, &h, "wrong-fingerprint"); err == nil {
		t.Fatal("guessed public lease identity")
	}
}

// Policy is provider configuration, never a label carried by a worker request.
func TestProcessHoldAllocationAndExpiry(t *testing.T) {
	for _, declared := range []bool{false, true} {
		t.Run(fmt.Sprint(declared), func(t *testing.T) {
			s, _, h := processHoldFixture(t)
			if _, err := s.DB().Exec("DELETE FROM task_queue"); err != nil {
				t.Fatal(err)
			}
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, []string{"engine"})
			policy, ok := any(l).(interface{ ConfigureProcessDrainPolicy(string, int) error })
			if !ok {
				t.Fatal("provider-derived process drain policy is missing")
			}
			if declared {
				if err := policy.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
					t.Fatal(err)
				}
			}
			enqueue := func(task string) {
				t.Helper()
				if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task, ProjectRoot: h.Root, RawPayload: json.RawMessage(`{"required_engine":"engine","task_spec":{"prompt":"work"}}`)}); err != nil {
					t.Fatal(err)
				}
			}
			enqueue("first")
			enqueue("second")
			first, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var flag bool
			if err := s.DB().QueryRow("SELECT process_drain_hold_required FROM task_queue WHERE id=?", first.RowID).Scan(&flag); err != nil || flag != declared {
				t.Fatalf("policy=%v err=%v", flag, err)
			}
			if declared {
				if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
					t.Fatalf("MaxParallel not enforced: %v", err)
				}
			}
			if _, err := s.DB().Exec("UPDATE task_queue SET lease_expires_at='2000-01-01T00:00:00.000000000Z' WHERE id=?", first.RowID); err != nil {
				t.Fatal(err)
			}
			_, err = l.LeaseTask(t.Context())
			holds, e := s.ListProcessHolds(t.Context())
			if e != nil {
				t.Fatal(e)
			}
			if declared {
				if !errors.Is(err, ErrQueueEmpty) || len(holds) != 1 || holds[0].QueueID != first.RowID {
					t.Fatalf("expiry restored capacity: err=%v holds=%v", err, len(holds))
				}
				original := holds[0]
				later := l.now().Add(30 * 24 * time.Hour)
				l.now = func() time.Time { return later }
				for range 3 {
					if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
						t.Fatal("age released unknown custody", err)
					}
				}
				aged, err := s.ListProcessHolds(t.Context())
				if err != nil || len(aged) != 1 || aged[0].ID != original.ID || aged[0].Revision != original.Revision || aged[0].CapacityState != "held" {
					t.Fatal("clock/poll retired unknown custody", err)
				}

			} else if err != nil || len(holds) != 0 {
				t.Fatalf("legacy changed: %v holds=%v", err, len(holds))
			}
		})
	}
}
func TestProcessHoldCheckpointDisposalVeto(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	if _, err := s.DB().Exec(`INSERT INTO gate_checkpoints(task_id,lease_token,lease_generation,execution_id,workspace_path,created_at,expires_at) VALUES('task',?,'7','execution','/retained','2026-10-31T12:00:00Z','2000-01-01T00:00:00Z')`, h.Lease.Token); err != nil {
		t.Fatal(err)
	}
	preserveProcessHold(t, s, ctx, h)
	cp := NewSQLiteCheckpointStore(s.DB())
	if automatic, err := cp.ListCheckpoints(t.Context()); err != nil || len(automatic) != 0 {
		t.Fatal("held checkpoint exposed to automatic resume/expiry", err)
	}
	if err := cp.DeleteCheckpoint(t.Context(), h.TaskID); !errors.Is(err, executor.ErrCheckpointRetained) {
		t.Fatalf("held checkpoint deletion allowed: %v", err)
	}
	var n int
	if err := s.DB().QueryRow("SELECT count(*) FROM gate_checkpoints WHERE task_id=?", h.TaskID).Scan(&n); err != nil || n != 1 {
		t.Fatal("retained checkpoint lost", err)
	}
}

func TestProcessHoldCompletionReclaimVeto(t *testing.T) {
	f := newCompletionFixture(t, "leased", 7)
	if _, err := f.store.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1 WHERE id=?", f.old.QueueID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithTx(t.Context(), func(store storage.Store) error {
		tx := store.(*txStore)
		if err := reserveLeaseWriter(t.Context(), tx.tx); err != nil {
			return err
		}
		_, err := tx.PreserveUnknownGrantDebt(t.Context(), f.old.QueueID, f.now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.reclaim(t.Context()); err == nil {
		t.Fatal("reclaimed unproven completion lock")
	}
	var generation int64
	if err := f.store.DB().QueryRow("SELECT lease_generation FROM task_queue WHERE id=?", f.old.QueueID).Scan(&generation); err != nil || generation != 7 {
		t.Fatal("reclaim discarded held identity", err)
	}
}
func TestProcessHoldPruneVeto(t *testing.T) {
	s, r, now := pruneQueueFixture(t)
	if _, err := s.DB().Exec("UPDATE task_queue SET process_drain_hold_required=1 WHERE id=?", r.LeaseToken); err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(t.Context(), func(store storage.Store) error {
		tx := store.(*txStore)
		if err := reserveLeaseWriter(t.Context(), tx.tx); err != nil {
			return err
		}
		_, err := tx.PreserveUnknownGrantDebt(t.Context(), r.LeaseToken, now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	called := false
	reason, removed, err := PruneWorktree(t.Context(), s, r, r.SourceRoot, now, func(context.Context) (bool, error) { return true, nil }, func(context.Context) error { called = true; return nil })
	if err != nil || removed || called || reason != "process-drain-hold" {
		t.Fatalf("pruned unproven process material: reason=%s removed=%v called=%v err=%v", reason, removed, called, err)
	}
}

func TestProcessHoldInitialProofCannotUpgradeCommittedUnknown(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	proof := public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "known", NotStarted: true, DrainKnown: true}}}
	h.HostNamespace = "local"
	h.Drain = public.ProcessDrain{State: "unknown", Evidence: proof.Evidence, Reason: "initial_settlement"}
	preserveProcessHold(t, s, ctx, h)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, []string{"engine"})
	err := s.WithTx(ctx, func(store storage.Store) error {
		_, err := l.SettleInitialProcessLossProof(ctx, store, h, proof)
		return err
	})
	if !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("post-settlement positive sample upgraded committed unknown", err)
	}
	got, err := s.GetProcessHold(ctx, h.ID)
	if err != nil || got.CapacityState != "held" || got.Revision != 1 {
		t.Fatal("committed unknown changed", err)
	}
}

func TestProcessHoldCapacityCountsAcquisitionOnce(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, []string{"engine"})
	if err := l.ConfigureProcessDrainPolicy("weft-local", 2); err != nil {
		t.Fatal(err)
	}
	// This is a capacity-accounting control, using fresh per-lease workspaces.
	// Persistent overlap is independently refused by the workspace tests.
	if err := l.ConfigureProcessWorkspaceProfile(public.ProcessDrainWorkspaceLeaseIsolated); err != nil {
		t.Fatal(err)
	}
	for _, task := range []string{"second", "third"} {
		if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task, ProjectRoot: h.Root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.LeaseTask(t.Context()); err != nil {
		t.Fatal("active and held copies consumed two capacity units", err)
	}
	if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatal("held plus active exceeded registered capacity", err)
	}
}

func TestRetiredGrantCapacityUsesOriginalGeneration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		released    bool
		maxParallel int
		want        error
	}{
		{"held_counts_once", false, 2, nil},
		{"held_still_occupies_slot", false, 1, ErrQueueEmpty},
		{"released_frees_slot", true, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctx, h := processHoldFixture(t)
			preserveProcessHold(t, s, ctx, h)
			if _, err := s.DB().Exec(`UPDATE task_queue SET external_effect_recovery_state='held',
				external_effect_recovery_grant=json_object('Generation',lease_generation),
				lease_generation=lease_generation+1 WHERE id=?`, h.QueueID); err != nil {
				t.Fatal(err)
			}
			if tc.released {
				if _, err := s.DB().Exec(`UPDATE worker_process_holds SET capacity_state='proven_drained',
					material_state='proven_drained',retirement_proof_json='{}' WHERE hold_id=?`, h.ID); err != nil {
					t.Fatal(err)
				}
			}
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, []string{"engine"})
			if err := l.ConfigureProcessDrainPolicy(h.Provider, tc.maxParallel); err != nil {
				t.Fatal(err)
			}
			tx, err := s.DB().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if err := l.processCapacityAvailable(t.Context(), tx); !errors.Is(err, tc.want) {
				t.Fatalf("capacity at limit %d = %v, want %v", tc.maxParallel, err, tc.want)
			}
		})
	}
}

func TestEffectHeldWithoutProcessHoldDoesNotConsumeCapacity(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	if _, err := s.DB().Exec(`UPDATE task_queue SET external_effect_recovery_state='held',
		external_effect_recovery_grant=json_object('Generation',lease_generation),
		lease_generation=lease_generation+1 WHERE id=?`, h.QueueID); err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), h.WorkerID, h.Root, []string{"engine"})
	if err := l.ConfigureProcessDrainPolicy(h.Provider, 1); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := l.processCapacityAvailable(ctx, tx); err != nil {
		t.Fatalf("effect-only hold consumed process capacity: %v", err)
	}
}
func TestProcessHoldTaskExclusionSurvivesWorkerChange(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	if _, err := s.DB().Exec("UPDATE task_queue SET status='failed' WHERE id=?", h.QueueID); err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "different-worker", h.Root, []string{"engine"})
	if err := l.ConfigureProcessDrainPolicy("weft-local", 2); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: h.TaskID, ProjectRoot: h.Root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatal("different worker reacquired held task", err)
	}
}

func TestProcessHoldEqualityUsesInstants(t *testing.T) {
	now := time.Now()
	h := storage.ProcessHold{ID: "hold", Lease: executor.LeaseRef{Token: "private", Generation: "1"}, HeldAt: now, ObservedAt: &now, Drain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}}, Release: &public.WorkerReleaseHoldResult{Audit: public.WorkerHoldReleaseAudit{RecordedAt: now, Snapshot: public.WorkerHoldReleaseSnapshot{CapturedAt: now, RetainedObservedAt: &now}}}}
	other := h
	instant := now.In(time.FixedZone("other representation", 3600))
	other.HeldAt, other.ObservedAt = instant, &instant
	receipt := *h.Release
	receipt.Audit.RecordedAt, receipt.Audit.Snapshot.CapturedAt, receipt.Audit.Snapshot.RetainedObservedAt = instant, instant, &instant
	other.Release = &receipt
	if !h.Equal(other) || !other.Equal(h) {
		t.Fatal("same instants compared as clock/location structures")
	}
	for _, change := range []func(*storage.ProcessHold){
		func(h *storage.ProcessHold) { h.Lease.Generation = "2" },
		func(h *storage.ProcessHold) { h.ReportDigest = "changed" },
		func(h *storage.ProcessHold) { h.ObservedAt = nil },
		func(h *storage.ProcessHold) { h.HeldAt = h.HeldAt.Add(time.Second) },
		func(h *storage.ProcessHold) { h.Revision++ },
		func(h *storage.ProcessHold) { h.Drain.State = "proven_drained" },
	} {
		changed := h
		change(&changed)
		if changed.Equal(h) {
			t.Fatal("different identity, evidence or revision compared equal")
		}
	}
}
