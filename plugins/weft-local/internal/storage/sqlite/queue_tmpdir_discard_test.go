package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type tmpdirDiscardFixture struct {
	s         *SQLiteStore
	leaser    *SQLiteTaskLeaser
	task      *model.Task
	ref       executor.LeaseRef
	run       string
	locator   string
	session   string
	now       time.Time
	processes bool
}

// heldTmpdirFixture leases one task as the claimant "owner" and holds its
// retained tmpdir row exactly as the worker does after uncovered changes.
func heldTmpdirFixture(t *testing.T, processes bool) *tmpdirDiscardFixture {
	t.Helper()
	ctx := t.Context()
	f := &tmpdirDiscardFixture{s: newTestStore(t), now: time.Now().UTC(), processes: processes}
	f.leaser = NewSQLiteTaskLeaserWithProjectRoot(f.s.DB(), "owner", f.s.projectRoot, []string{"engine"})
	f.leaser.ConfigureExternalEffectWorkspaceKind(public.ExternalEffectWorkspaceTmpdir)
	// A tmpdir worker registers its private allocation root; acquisition
	// records the run's allocation beneath it.
	root := filepath.Join(t.TempDir(), "allocations")
	f.leaser.ConfigureExternalEffectRuntimeLocator(root)
	if processes {
		if err := f.leaser.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return f.now }); err != nil {
		t.Fatal(err)
	}
	input := runQueueInput()
	f.task = enterCheckedSQLiteWork(t, f.s, sessionTask(t, f.s))
	input.TaskID, input.ProjectRoot = f.task.ID, f.s.projectRoot
	if err := f.leaser.Enqueue(ctx, input); err != nil {
		t.Fatal(err)
	}
	leaseCtx := ctx
	if processes {
		leaseCtx = WithProcessRecoverySelection(ctx, recoveryTestHost())
	}
	grant, err := f.leaser.LeaseTask(leaseCtx)
	if err != nil {
		t.Fatal(err)
	}
	f.ref, f.run = grant.Run.Lease, grant.Run.RunID
	session, err := f.s.BeginWorkSession(ctx, model.BeginWorkSession{TaskID: f.task.ID, AgentID: "owner", RepoRoot: f.s.projectRoot,
		ExecutionSource: "daemon.worker", BaselineGitSHA: "baseline", Metadata: map[string]string{
			"run_id": f.run, "lease_queue_row_id": f.ref.Token, "lease_generation": f.ref.Generation, "lease_worker_id": "owner"}})
	if err != nil {
		t.Fatal(err)
	}
	f.session = session.ID
	// The worker holds the allocation acquisition recorded for this grant.
	if f.locator, err = executor.TmpdirAllocationPath(root, f.ref); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.locator, "checkout"), 0o700); err != nil {
		t.Fatal(err)
	}
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: f.task.ID, ExecutionID: "execution", Lease: f.ref, Run: grant.Run})
	if err := f.leaser.HoldWorkspaceRecovery(bound, f.ref, public.TmpdirRecoveryHoldReason, f.locator); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *tmpdirDiscardFixture) intent(t *testing.T) public.WorkspaceRecoveryDiscardHeldParams {
	t.Helper()
	fingerprint, err := public.OutsideDecisionLeaseDigest("workspace_recovery", f.ref)
	if err != nil {
		t.Fatal(err)
	}
	return public.WorkspaceRecoveryDiscardHeldParams{LeaseFingerprint: fingerprint, ExpectedLeaseGeneration: f.ref.Generation,
		OperationID: uuid.NewString(), Reason: "inspected and exported the checkout"}
}

type tmpdirDiscardObservation struct {
	status, state, terminal, expiry, reason, grant string
	generation, audits, histories                  int64
	claimedBy, sessionStatus                       string
}

func (f *tmpdirDiscardFixture) observe(t *testing.T) tmpdirDiscardObservation {
	t.Helper()
	ctx := t.Context()
	var o tmpdirDiscardObservation
	var terminal, expiry, reason, grant sql.NullString
	if err := f.s.DB().QueryRowContext(ctx, `SELECT status,external_effect_recovery_state,terminal_at,lease_expires_at,
		external_effect_recovery_reason,external_effect_recovery_grant,lease_generation FROM task_queue WHERE id=?`, f.ref.Token).Scan(
		&o.status, &o.state, &terminal, &expiry, &reason, &grant, &o.generation); err != nil {
		t.Fatal(err)
	}
	o.terminal, o.expiry, o.reason, o.grant = terminal.String, expiry.String, reason.String, grant.String
	if err := f.s.DB().QueryRowContext(ctx, `SELECT count(*) FROM tmpdir_recovery_discards`).Scan(&o.audits); err != nil {
		t.Fatal(err)
	}
	entries, err := f.s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: f.task.ID})
	if err != nil {
		t.Fatal(err)
	}
	o.histories = int64(len(entries))
	task, err := f.s.GetTask(ctx, f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	o.claimedBy = task.ClaimedBy
	session, err := f.s.GetWorkSession(ctx, f.session)
	if err != nil {
		t.Fatal(err)
	}
	o.sessionStatus = string(session.Status)
	return o
}

type releasedClaim struct{ task, owner string }

func (f *tmpdirDiscardFixture) discard(t *testing.T, p public.WorkspaceRecoveryDiscardHeldParams, actor string, released *[]releasedClaim) (public.WorkspaceRecoveryDiscardHeldResult, error) {
	t.Helper()
	var result public.WorkspaceRecoveryDiscardHeldResult
	err := f.s.WithTx(t.Context(), func(tx storage.Store) error {
		port, ok := tx.(storage.TmpdirRecoveryDiscarder)
		if !ok {
			return errors.New("missing tmpdir recovery discard owner")
		}
		var err error
		result, err = port.DiscardTmpdirRecoveryHold(t.Context(), p, actor, func() time.Time { return f.now }, func(ctx context.Context, tx storage.Store, task, owner string) error {
			*released = append(*released, releasedClaim{task, owner})
			native, ok := tx.(*txStore)
			if !ok {
				return errors.New("native transaction required")
			}
			_, err := native.tx.ExecContext(ctx, `UPDATE tasks SET status='todo',claimed_by='',claimed_at=NULL WHERE id=? AND claimed_by=?`, task, owner)
			return err
		})
		return err
	})
	return result, err
}

func TestDiscardHeldTmpdirRecoveryFenceAuditAndReplay(t *testing.T) {
	f := heldTmpdirFixture(t, false)
	held := f.observe(t)
	if held.status != "leased" || held.state != "held" || held.claimedBy != "owner" || held.sessionStatus != string(model.WorkSessionStatusActive) {
		t.Fatalf("fixture did not hold the row: %+v", held)
	}
	var released []releasedClaim
	refused := func(name string, p public.WorkspaceRecoveryDiscardHeldParams, actor string) {
		t.Helper()
		if _, err := f.discard(t, p, actor, &released); !errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
			t.Fatalf("%s: want conflict, got %v", name, err)
		}
		if got := f.observe(t); got != held || len(released) != 0 {
			t.Fatalf("%s: refused discard wrote: got %+v released=%v, want %+v", name, got, released, held)
		}
	}
	original, _ := strconv.ParseInt(f.ref.Generation, 10, 64)
	for _, generation := range []int64{original - 1, original + 1, original + 2} {
		p := f.intent(t)
		p.ExpectedLeaseGeneration = strconv.FormatInt(generation, 10)
		refused("generation "+p.ExpectedLeaseGeneration, p, "uid:501")
	}
	// The fingerprint of the held generation is not the listed original.
	successor, _ := public.OutsideDecisionLeaseDigest("workspace_recovery", executor.LeaseRef{Token: f.ref.Token, Generation: strconv.FormatInt(original+1, 10)})
	p := f.intent(t)
	p.LeaseFingerprint = successor
	refused("successor fingerprint", p, "uid:501")
	refused("label actor", f.intent(t), "operator")

	p = f.intent(t)
	result, err := f.discard(t, p, "uid:501", &released)
	if err != nil {
		t.Fatal(err)
	}
	a := result.Audit
	if result.Replayed || a.OperationID != p.OperationID || a.LeaseFingerprint != p.LeaseFingerprint || a.LeaseGeneration != f.ref.Generation ||
		a.Actor != "uid:501" || a.ActorSource != "local_os_project_owner" || a.Reason != p.Reason || a.TaskID != f.task.ID || a.RunID != f.run ||
		a.HoldReason != public.TmpdirRecoveryHoldReason || a.RuntimeLocator != f.locator || a.Disposition != "operator_discarded" ||
		a.QueueStatus != "failed" || a.TaskEffect != "released" || a.Provider != "weft-local" || !a.RecordedAt.Equal(f.now) {
		t.Fatalf("unexpected receipt: %+v", result)
	}
	if len(released) != 1 || released[0] != (releasedClaim{f.task.ID, "owner"}) {
		t.Fatalf("claim release = %v", released)
	}
	done := f.observe(t)
	if done.status != "failed" || done.terminal == "" || done.expiry != "" || done.state != "out_of_scope" || done.reason != "" || done.grant != "" ||
		done.generation != held.generation || done.audits != 1 || done.histories != held.histories+1 || done.claimedBy != "" ||
		done.sessionStatus != string(model.WorkSessionStatusRevoked) {
		t.Fatalf("unexpected discard effect: held=%+v done=%+v", held, done)
	}
	if _, err := os.Stat(filepath.Join(f.locator, "checkout")); err != nil {
		t.Fatalf("discard touched the retained allocation: %v", err)
	}
	entries, err := f.s.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: f.task.ID})
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.ChangedBy != "uid:501" || last.Reason != "tmpdir recovery discard operation="+p.OperationID+": "+p.Reason {
		t.Fatalf("history does not expose the operator decision: %+v", last)
	}
	holds, err := f.s.ListWorkspaceRecoveryHolds(t.Context(), f.s.projectRoot)
	if err != nil || len(holds) != 0 {
		t.Fatalf("discarded row is still listed: %+v err=%v", holds, err)
	}

	replay, err := f.discard(t, p, "uid:501", &released)
	if err != nil || !replay.Replayed || replay.Audit != a || len(released) != 1 {
		t.Fatalf("exact replay: %+v err=%v released=%v", replay, err, released)
	}
	if got := f.observe(t); got != done {
		t.Fatalf("replay wrote: got %+v want %+v", got, done)
	}
	changed := p
	changed.Reason = "a different reason"
	if _, err := f.discard(t, changed, "uid:501", &released); !errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
		t.Fatalf("operation reuse with a different intent: %v", err)
	}
	if _, err := f.discard(t, p, "uid:502", &released); !errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
		t.Fatalf("operation reuse by a different actor: %v", err)
	}
	if _, err := f.discard(t, f.intent(t), "uid:501", &released); !errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
		t.Fatalf("second operation on a discarded row: %v", err)
	}
	if got := f.observe(t); got != done || len(released) != 1 {
		t.Fatalf("refused replays wrote: got %+v want %+v", got, done)
	}
	other := NewSQLiteTaskLeaserWithProjectRoot(f.s.DB(), "another-worker", f.s.projectRoot, []string{"engine"})
	if next, err := other.LeaseTask(t.Context()); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("discarded row reached admission: %+v err=%v", next, err)
	}
}

func TestDiscardHeldTmpdirRecoveryRefusesIneligibleRows(t *testing.T) {
	for name, mutate := range map[string]string{
		"managed kind":   `UPDATE task_queue SET external_effect_recovery_workspace_kind='managed' WHERE id=?`,
		"other reason":   `UPDATE task_queue SET external_effect_recovery_reason='process_recovery_unknown' WHERE id=?`,
		"not held":       `UPDATE task_queue SET external_effect_recovery_state='evidence_required' WHERE id=?`,
		"terminal":       `UPDATE task_queue SET status='failed' WHERE id=?`,
		"foreign grant":  `UPDATE task_queue SET external_effect_recovery_grant=json_set(external_effect_recovery_grant,'$.QueueID','elsewhere') WHERE id=?`,
		"grant advanced": `UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`,
	} {
		t.Run(name, func(t *testing.T) {
			f := heldTmpdirFixture(t, false)
			if _, err := f.s.DB().Exec(mutate, f.ref.Token); err != nil {
				t.Fatal(err)
			}
			before := f.observe(t)
			var released []releasedClaim
			if _, err := f.discard(t, f.intent(t), "uid:501", &released); !errors.Is(err, storage.ErrTmpdirRecoveryConflict) {
				t.Fatalf("want conflict, got %v", err)
			}
			if got := f.observe(t); got != before || len(released) != 0 {
				t.Fatalf("refused discard wrote: got %+v want %+v", got, before)
			}
		})
	}
}

func TestDiscardHeldTmpdirRecoveryWaitsForProcessHoldRelease(t *testing.T) {
	f := heldTmpdirFixture(t, true)
	before := f.observe(t)
	var released []releasedClaim
	if _, err := f.discard(t, f.intent(t), "uid:501", &released); !errors.Is(err, storage.ErrTmpdirRecoveryProcessHeld) {
		t.Fatalf("want process-held refusal, got %v", err)
	}
	if got := f.observe(t); got != before || len(released) != 0 {
		t.Fatalf("refused discard wrote: got %+v want %+v", got, before)
	}
	holds, err := f.s.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatalf("process holds = %+v err=%v", holds, err)
	}
	if r, err := releaseProcessTest(t, f.s, releaseIntent(holds[0].ID), "uid:501", nil); err != nil || r.Audit.QueueEffect != "still_held" {
		t.Fatalf("release-hold: %+v err=%v", r, err)
	}
	result, err := f.discard(t, f.intent(t), "uid:501", &released)
	if err != nil || result.Audit.QueueStatus != "failed" {
		t.Fatalf("discard after release-hold: %+v err=%v", result, err)
	}
}

// The discard's lock authority must stand on its own: it never admits a lock
// while the grant's process-capacity hold is still held, whatever the caller.
func TestTmpdirDiscardLockAuthorityRequiresAuditedProcessRelease(t *testing.T) {
	f := heldTmpdirFixture(t, true)
	original, _ := strconv.ParseInt(f.ref.Generation, 10, 64)
	want := CompletionLock{TaskID: f.task.ID, LockerID: "owner", QueueID: f.ref.Token, Generation: original, Root: f.s.projectRoot}
	grant := tmpdirDiscardGrant{queueID: f.ref.Token, generation: original}
	authorized := func(ctx context.Context, lock CompletionLock) bool {
		t.Helper()
		return tmpdirDiscardLockAuthorized(ctx, f.s.DB(), lock)
	}
	bound := context.WithValue(t.Context(), tmpdirDiscardLockKey{}, grant)
	if authorized(bound, want) {
		t.Fatal("lock authority admitted while the process-capacity hold is still held")
	}
	holds, err := f.s.ListProcessHolds(t.Context())
	if err != nil || len(holds) != 1 {
		t.Fatalf("process holds = %+v err=%v", holds, err)
	}
	if _, err := releaseProcessTest(t, f.s, releaseIntent(holds[0].ID), "uid:501", nil); err != nil {
		t.Fatal(err)
	}
	if !authorized(bound, want) {
		t.Fatal("lock authority refused after audited process-hold release")
	}
	successor := want
	successor.Generation = original + 1
	other := want
	other.QueueID = "another-row"
	for name, ctx := range map[string]context.Context{
		"no authority":        t.Context(),
		"other grant's queue": context.WithValue(t.Context(), tmpdirDiscardLockKey{}, tmpdirDiscardGrant{queueID: "another-row", generation: original}),
	} {
		if authorized(ctx, want) {
			t.Fatalf("%s admitted the discarded grant's lock", name)
		}
	}
	if authorized(bound, successor) || authorized(bound, other) {
		t.Fatal("lock authority admitted a lock of another acquisition")
	}
	if _, err := f.s.DB().Exec(`UPDATE worker_process_holds SET queue_id='another-row'`); err != nil {
		t.Fatal(err)
	}
	if authorized(bound, want) {
		t.Fatal("lock authority admitted while another row's drain is unproven")
	}
}
