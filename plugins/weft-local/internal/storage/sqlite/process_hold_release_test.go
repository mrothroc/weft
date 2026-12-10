package sqlite

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type testedProcessReleaser interface {
	ReleaseProcessHold(context.Context, public.WorkerReleaseHoldParams, string, func() time.Time, storage.SchedulerDispatchRelease) (public.WorkerReleaseHoldResult, error)
}

func releaseProcessTest(t *testing.T, s *SQLiteStore, p public.WorkerReleaseHoldParams, actor string, callback storage.SchedulerDispatchRelease) (public.WorkerReleaseHoldResult, error) {
	t.Helper()
	var r public.WorkerReleaseHoldResult
	err := s.WithTx(context.Background(), func(tx storage.Store) error {
		port, ok := tx.(testedProcessReleaser)
		if !ok {
			return errors.New("missing explicit operator release owner")
		}
		var err error
		r, err = port.ReleaseProcessHold(context.Background(), p, actor, time.Now, callback)
		return err
	})
	return r, err
}
func releaseIntent(id string) public.WorkerReleaseHoldParams {
	return public.WorkerReleaseHoldParams{HoldID: id, ExpectedHoldRevision: 1, OperationID: uuid.NewString(), Reason: "explicit risk accepted"}
}
func TestProcessHoldReleaseAuditReplayAndSingleTransition(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	other := h
	other.ID = "other"
	other.QueueID = "queue-other"
	other.TaskID = "task-other"
	other.RunID = "run-other"
	if _, err := s.DB().Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,leased_by,lease_generation,run_id,run_attempt,placement,project_root,process_drain_hold_required) SELECT 'queue-other','task-other',task_spec,status,leased_by,lease_generation,'run-other',run_attempt,placement,project_root,process_drain_hold_required FROM task_queue WHERE id='queue'`); err != nil {
		t.Fatal(err)
	}
	// A second independent hold must not be affected by this decision.
	// Its binding is intentionally kept separate from the first request.
	preserveProcessHold(t, s, processHoldContext(other), other)
	p := releaseIntent(h.ID)
	r, err := releaseProcessTest(t, s, p, "uid:123", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(r)
	if _, err := public.DecodeWorkerReleaseHoldResult(raw); err != nil {
		t.Fatal(err)
	}
	if r.Replayed || r.Audit.Actor != "uid:123" || r.Audit.ActorSource != "local_os_project_owner" || r.Audit.QueueEffect != "not_runnable" || r.Audit.Snapshot.FreshCensusState != "unavailable" {
		t.Fatalf("bad receipt: %+v", r.Audit)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || saved.CapacityState != "operator_released_unproven" || saved.MaterialState != "unknown" || saved.Release == nil {
		t.Fatal("release lost custody/audit")
	}
	untouched, err := s.GetProcessHold(ctx, other.ID)
	if err != nil || untouched.Revision != 1 || untouched.CapacityState != "held" {
		t.Fatal("released another hold", err)
	}
	replay, err := releaseProcessTest(t, s, p, "uid:123", nil)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(r.Audit, replay.Audit) {
		t.Fatal("audit replay changed", err)
	}
	for _, change := range []func(*public.WorkerReleaseHoldParams){func(p *public.WorkerReleaseHoldParams) { p.Reason = "changed" }, func(p *public.WorkerReleaseHoldParams) { p.OperationID = uuid.NewString() }, func(p *public.WorkerReleaseHoldParams) { p.ExpectedHoldRevision = 2 }} {
		bad := p
		change(&bad)
		if _, err := releaseProcessTest(t, s, bad, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
			t.Fatal("changed intent accepted", err)
		}
	}
	if _, err := releaseProcessTest(t, s, p, "uid:456", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("changed actor accepted", err)
	}
}
func TestWorkerReleaseHoldRefusesProofAfterList(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	p := releaseIntent(h.ID)
	// The canonical proof owner, not a forged worker report, wins the same revision.
	raw, _ := json.Marshal(public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "never-started", NotStarted: true, DrainKnown: true}}})
	if err := s.WithTx(ctx, func(tx storage.Store) error { return compareAndSwapProcessHoldProof(ctx, tx.(*txStore), h.ID, 1, raw) }); err != nil {
		t.Fatal(err)
	}
	if _, err := releaseProcessTest(t, s, p, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("stale list accepted after proof", err)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Revision != 2 || saved.Release != nil || saved.CapacityState != "proven_drained" {
		t.Fatal("proof winner changed")
	}
}
func TestWorkerReleaseHoldRefusesSecondReleaseWithOldRevision(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	p := releaseIntent(h.ID)
	if _, err := releaseProcessTest(t, s, p, "uid:123", nil); err != nil {
		t.Fatal(err)
	}
	p.OperationID = uuid.NewString()
	if _, err := releaseProcessTest(t, s, p, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("second release succeeded", err)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil || saved.Revision != 2 {
		t.Fatal("more than one transition", err)
	}
}

func processHoldContext(h storage.ProcessHold) context.Context {
	return executor.WithLeaseBinding(context.Background(), executor.LeaseBinding{TaskID: h.TaskID, ExecutionID: h.ExecutionID, Lease: h.Lease, Run: executor.RunBinding{RunID: h.RunID, Attempt: h.Attempt}})
}

func TestProcessHoldReleaseConcurrentCASAndChangedRevision(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil)
			results <- err
		}()
	}
	close(start)
	success, conflict := 0, 0
	for range 2 {
		err := <-results
		if err == nil {
			success++
		} else if errors.Is(err, storage.ErrProcessHoldConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("CAS winners=%d losers=%d", success, conflict)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil || saved.Revision != 2 || saved.Release == nil {
		t.Fatal("more than one capacity transition", err)
	}
}
func TestProcessHoldReleaseOperationIDCannotNameAnotherHold(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	p := releaseIntent(h.ID)
	if _, err := releaseProcessTest(t, s, p, "uid:123", nil); err != nil {
		t.Fatal(err)
	}
	p.HoldID = "other"
	if _, err := releaseProcessTest(t, s, p, "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("operation reused for another hold", err)
	}
}

func TestProcessHoldReleaseRacesDrainProof(t *testing.T) {
	for range 8 {
		s, ctx, h := processHoldFixture(t)
		preserveProcessHold(t, s, ctx, h)
		proof, _ := json.Marshal(public.ProcessDrain{State: "proven_drained", Evidence: []execproc.ProcessEvidence{{Nonce: "never-started", NotStarted: true, DrainKnown: true}}})
		start := make(chan struct{})
		results := make(chan error, 2)
		go func() {
			<-start
			_, err := releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil)
			results <- err
		}()
		go func() {
			<-start
			results <- s.WithTx(ctx, func(tx storage.Store) error {
				return compareAndSwapProcessHoldProof(ctx, tx.(*txStore), h.ID, 1, proof)
			})
		}()
		close(start)
		winners := 0
		for range 2 {
			err := <-results
			if err == nil {
				winners++
			} else if !errors.Is(err, storage.ErrProcessHoldConflict) {
				t.Fatal(err)
			}
		}
		saved, err := s.GetProcessHold(ctx, h.ID)
		if err != nil || winners != 1 || saved.Revision != 2 || saved.CapacityState == "held" {
			t.Fatal("proof/release double retirement", err)
		}
	}
}

func TestProcessHoldReleaseRefusesChangedHeldRevision(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	if _, err := s.DB().Exec(`UPDATE worker_process_holds SET hold_revision=2 WHERE hold_id=?`, h.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil); !errors.Is(err, storage.ErrProcessHoldConflict) {
		t.Fatal("changed held revision accepted", err)
	}
	saved, err := s.GetProcessHold(ctx, h.ID)
	if err != nil || saved.Revision != 2 || saved.CapacityState != "held" || saved.Release != nil {
		t.Fatal("refusal mutated hold", err)
	}
}

func TestReleasedHoldWorkspaceAdmission(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	preserveProcessHold(t, s, ctx, h)
	if _, err := releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil); err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"", "persistent_root", "lease_isolated"} {
		t.Run(profile, func(t *testing.T) {
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "restarted-worker", h.Root, []string{"engine"})
			if err := l.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
				t.Fatal(err)
			}
			port, ok := any(l).(interface {
				ConfigureProcessWorkspaceProfile(string) error
				CheckProcessWorkspaceAdmission(context.Context, storage.Store) error
			})
			if !ok {
				t.Fatal("missing durable workspace admission owner")
			}
			if err := port.ConfigureProcessWorkspaceProfile(profile); err != nil {
				t.Fatal(err)
			}
			err := s.WithTx(context.Background(), func(tx storage.Store) error { return port.CheckProcessWorkspaceAdmission(context.Background(), tx) })
			if (err == nil) != (profile == "lease_isolated") {
				t.Fatalf("released material admission profile=%s err=%v", profile, err)
			}
		})
	}
}

func TestReleasedHoldIsolatedSuccessorCheckpointKeepsSeparateLedger(t *testing.T) {
	s, _, template := processHoldFixture(t)
	if _, err := s.DB().Exec("DELETE FROM task_queue"); err != nil {
		t.Fatal(err)
	}
	task := sessionTask(t, s)
	original := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "original-worker", template.Root, []string{"engine"})
	original.ConfigureExternalEffectWorkspaceKind(public.ExternalEffectWorkspaceProject)
	if err := original.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
		t.Fatal(err)
	}
	if err := original.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: template.Root, RawPayload: json.RawMessage(`{"required_engine":"engine","task_spec":{}}`)}); err != nil {
		t.Fatal(err)
	}
	first, err := original.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{TaskID: task.ID, ExecutionID: "original-execution", Lease: first.Run.Lease, Run: first.Run}
	ctx := executor.WithLeaseBinding(t.Context(), binding)
	cp := executor.GateCheckpoint{CommandID: "original-command", TaskID: task.ID, LeaseToken: binding.Lease.Token, LeaseGeneration: binding.Lease.Generation, ExecutionID: binding.ExecutionID, WorkspacePath: template.Root, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour), Invocations: []executor.GateInvocation{{InvocationID: "original-ledger", Status: executor.GateInvocationCompleted}}}
	if err = NewLeaseCheckpointStore(original).SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	h := storage.ProcessHold{ID: "hold", Provider: "weft-local", WorkerID: "original-worker", Root: template.Root, HostNamespace: "local", QueueID: first.RowID, TaskID: task.ID, RunID: first.Run.RunID, Attempt: first.Run.Attempt, ExecutionID: binding.ExecutionID, Lease: binding.Lease, MaterialRoot: template.Root, HeldAt: time.Now(), Drain: template.Drain}
	saved := preserveProcessHold(t, s, ctx, h)
	if _, err = releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil); err != nil {
		t.Fatal(err)
	}
	restarted := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "isolated-worker", template.Root, []string{"engine"})
	if err = restarted.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
		t.Fatal(err)
	}
	if err = restarted.ConfigureProcessWorkspaceProfile("lease_isolated"); err != nil {
		t.Fatal(err)
	}
	second, err := restarted.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	next := executor.LeaseBinding{TaskID: task.ID, ExecutionID: "successor-execution", Lease: second.Run.Lease, Run: second.Run}
	nextCtx := executor.WithLeaseBinding(t.Context(), next)
	cp.CommandID = "successor-command"
	cp.LeaseToken = next.Lease.Token
	cp.LeaseGeneration = next.Lease.Generation
	cp.ExecutionID = next.ExecutionID
	cp.WorkspacePath = t.TempDir()
	cp.Invocations = []executor.GateInvocation{{InvocationID: "successor-first", Status: executor.GateInvocationCompleted}}
	store := NewLeaseCheckpointStore(restarted)
	unsafe := cp
	unsafe.WorkspacePath = template.Root
	if err = store.SaveCheckpoint(nextCtx, unsafe); !errors.Is(err, executor.ErrCheckpointRetained) {
		t.Fatal("isolated label bypassed actual root overlap", err)
	}
	if err = store.SaveCheckpoint(nextCtx, cp); err != nil {
		t.Fatal("isolated successor cannot save its own checkpoint", err)
	}
	cp.CommandID = "successor-next"
	cp.Invocations = []executor.GateInvocation{{InvocationID: "successor-second", Status: executor.GateInvocationCompleted}}
	if err = store.SaveCheckpoint(nextCtx, cp); err != nil {
		t.Fatal(err)
	}
	var ledger string
	if err = s.DB().QueryRow("SELECT gate_invocations FROM gate_checkpoints WHERE task_id=?", task.ID).Scan(&ledger); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ledger, "original-ledger") || !strings.Contains(ledger, "successor-first") || !strings.Contains(ledger, "successor-second") {
		t.Fatal("cross-acquisition ledger merge/reset")
	}
	retained, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || !bytes.Equal(saved.RetainedCheckpointJSON, retained.RetainedCheckpointJSON) || retained.MaterialState != "unknown" {
		t.Fatal("original inspection copy lost", err)
	}
	if err = store.DeleteCheckpoint(t.Context(), task.ID); !errors.Is(err, executor.ErrCheckpointRetained) {
		t.Fatal("unbound cleanup cleared held material", err)
	}
	if err = restarted.UpdateStatus(nextCtx, next.Lease.Token, "completed"); err != nil {
		t.Fatal(err)
	}
	if err = store.DeleteCheckpoint(nextCtx, task.ID); err != nil {
		t.Fatal("confirmed successor cannot remove its own projection", err)
	}
	afterCleanup, err := s.GetProcessHold(t.Context(), h.ID)
	if err != nil || !bytes.Equal(saved.RetainedCheckpointJSON, afterCleanup.RetainedCheckpointJSON) {
		t.Fatal("successor cleanup removed old inspection record", err)
	}
}

func TestProcessWorkspaceRootContainmentAliasesAndLegacy(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	h.HostNamespace = "local"
	preserveProcessHold(t, s, ctx, h)
	if _, err := releaseProcessTest(t, s, releaseIntent(h.ID), "uid:123", nil); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(h.Root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	sibling := h.Root + "-sibling"
	if err := os.Mkdir(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(sibling) })
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(h.Root, alias); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		root   string
		denied bool
	}{{h.Root, true}, {nested, true}, {filepath.Dir(h.Root), true}, {alias, true}, {sibling, false}, {"", true}}
	parent := filepath.Dir(h.Root)
	caseAlias := filepath.Join(filepath.Dir(parent), strings.ToUpper(filepath.Base(parent)), filepath.Base(h.Root))
	if originalInfo, err := os.Stat(h.Root); err == nil {
		if aliasInfo, err := os.Stat(caseAlias); err == nil && os.SameFile(originalInfo, aliasInfo) {
			cases = append(cases, struct {
				root   string
				denied bool
			}{caseAlias, true})
		}
	}
	for _, tc := range cases {
		l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "another-worker", tc.root, []string{"engine"})
		if err := l.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
			t.Fatal(err)
		}
		err := s.WithTx(context.Background(), func(tx storage.Store) error { return l.CheckProcessWorkspaceAdmission(context.Background(), tx) })
		if (err != nil) != tc.denied {
			t.Fatalf("component containment refused=%t want=%t", err != nil, tc.denied)
		}
	}
	legacy := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "old-worker", h.Root, []string{"engine"})
	if err := legacy.CheckProcessWorkspaceAdmission(t.Context(), s); err != nil {
		t.Fatal("undeclared behavior changed", err)
	}
}

func TestProcessWorkspaceRejectsNonDirectoryAnchor(t *testing.T) {
	s, ctx, h := processHoldFixture(t)
	h.HostNamespace = "local"
	preserveProcessHold(t, s, ctx, h)
	if err := os.Remove(h.Root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.Root, []byte("not a retained directory"), 0600); err != nil {
		t.Fatal(err)
	}
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "another-worker", t.TempDir(), []string{"engine"})
	if err := l.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
		t.Fatal(err)
	}
	err := s.WithTx(context.Background(), func(tx storage.Store) error { return l.CheckProcessWorkspaceAdmission(context.Background(), tx) })
	if err == nil {
		t.Fatal("ambiguous material location admitted persistent reuse")
	}
}
