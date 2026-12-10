package dispatch_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestRejectedEnqueueKeyTerminal(t *testing.T) {
	const marker = "X_MARKER_9f3"
	c := &collaborators{}
	refusal := &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: marker}
	q := &enqueueAcceptanceProbe{collaborators: c, cause: &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: refusal}}
	root := t.TempDir()
	journal := admissionstore.New(filepath.Join(root, "admissions.db"))
	deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, AdmissionJournal: journal, Enqueuer: q, WorkSessionBeginner: c}
	input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "terminal"}
	first, err := dispatch.NewService(deps).PrepareEnqueue(context.Background(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	if !errors.Is(err, dispatch.ErrAdmissionRejected) || out.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("expected settled admission rejection, got outcome %q and error %v", out.SubmissionOutcome, err)
	}
	if dispatch.ClassifySubmission(err) != dispatch.SubmissionRejected {
		t.Error("returned error lost typed submission rejection")
	}
	if strings.Contains(err.Error(), marker) {
		t.Error("returned error contains provider text")
	}
	if out.SubmissionError == "" || strings.Contains(out.SubmissionError, marker) {
		t.Error("submission diagnostic is empty or contains provider text")
	}
	view, err := journal.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: out.AdmissionKey, RunID: out.RunID}, "test")
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Attempts) != 1 || view.Attempts[0].Outcome != string(dispatch.SubmissionRejected) {
		t.Fatal("journal did not record the rejected submission attempt")
	}
	if len(view.Audit) != 1 || len(view.Audit[0].Displayed) == 0 || strings.Contains(string(view.Audit[0].Displayed), marker) {
		t.Error("recorded lifecycle diagnostic is empty or contains provider text")
	}
	q.cause = nil
	retry, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := retry.Submit(t.Context())
	retry.FinalizeSession(t.Context())
	if err == nil || got.RunID != out.RunID || got.SubmissionOutcome != dispatch.SubmissionRejected || len(c.requests) != 1 {
		t.Fatalf("rejected key revived: %+v %+v %v calls=%d", out, got, err, len(c.requests))
	}
}

func TestUnusedSealedEnqueuePreventsProviderEntry(t *testing.T) {
	c := &collaborators{}
	s := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: c})
	input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "sealed"}
	creator, err := s.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	stale, err := s.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	creator.FinalizeSession(t.Context())
	if _, err = stale.Submit(t.Context()); !errors.Is(err, dispatch.ErrAdmissionRejected) || len(c.requests) != 0 {
		t.Fatalf("sealed provider entry: %v calls=%d", err, len(c.requests))
	}
}

// A contract barrier runs after the submission snapshot but before intent grant.
type journalBarrierQueue struct {
	safetyQueue
	negotiate func()
	enter     func()
}

func (q *journalBarrierQueue) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	if q.negotiate != nil {
		q.negotiate()
	}
	return dispatch.SubmissionDedupAttestation{Contract: admissionstore.DedupContract, NamespaceID: q.receiptProvider().Namespace}, nil
}
func (q *journalBarrierQueue) SubmitTask(ctx context.Context, r dispatch.EnqueueRequest) error {
	if q.enter != nil {
		q.enter()
	}
	return q.safetyQueue.SubmitTask(ctx, r)
}
func TestSealAtIntentBoundaryPreventsProviderEntry(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	d, _, _ := safetyFixture(t)
	d.WorkSessionBeginner = nil
	entered, release := make(chan struct{}), make(chan struct{})
	q := &journalBarrierQueue{negotiate: func() { close(entered); <-release }}
	d.Enqueuer = q
	a, e := safetyPrepare(t.Context(), d, false, "seal-boundary")
	if e != nil {
		t.Fatal(e)
	}
	b, e := safetyPrepare(t.Context(), d, false, "seal-boundary")
	if e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := b.submit(t.Context()); done <- e }()
	<-entered
	a.finalize(t.Context())
	close(release)
	if e = <-done; e == nil || q.count() != 0 {
		t.Fatalf("sealed grant sent: %v calls=%d", e, q.count())
	}
}
func TestUnusedSealedRedispatchPreventsLifecycleEntry(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d, _, _ := safetyFixture(t)
	d.WorkSessionBeginner = nil
	a, e := safetyPrepare(ctx, d, true, "seal-reopen")
	if e != nil {
		t.Fatal(e)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var checks atomic.Int32
	var armed atomic.Bool
	d.ValidateBindings = func(string) error {
		if armed.Load() && checks.Add(1) == 2 {
			close(entered)
			<-release
		}
		return nil
	}
	b, e := safetyPrepare(ctx, d, true, "seal-reopen")
	if e != nil {
		t.Fatal(e)
	}
	armed.Store(true)
	// Pause inside the lifecycle lock, before GrantEffect.
	done := make(chan error, 1)
	go func() { _, e := b.submit(ctx); done <- e }()
	safetyWait(t, ctx, entered, "effect lock acquired before grant")
	a.finalize(ctx)
	close(release)
	e = safetyWait(t, ctx, done, "stale reopen")
	probe := d.Hydration.Lifecycle.(*redispatchProbe)
	for _, effect := range probe.effects {
		if effect == "reopen" {
			t.Fatalf("sealed lifecycle entered: %v %v", e, probe.effects)
		}
	}
}
func TestQueueRPCRequiresAcknowledgedIntent(t *testing.T) {
	for _, red := range []bool{false, true} {
		t.Run(fmt.Sprint(red), func(t *testing.T) {
			d, _, q := safetyFixture(t)
			p, e := safetyPrepare(t.Context(), d, red, "failed-intent")
			if e != nil {
				t.Fatal(e)
			}
			db, e := sql.Open("sqlite", filepath.Join(d.ProjectRoot, "safety.db"))
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = db.Close() }()
			if _, e = db.Exec("CREATE TRIGGER fail_intent BEFORE INSERT ON dispatch_enqueue_attempts BEGIN SELECT RAISE(ABORT,'intent commit refused'); END"); e != nil {
				t.Fatal(e)
			}
			_, e = p.submit(t.Context())
			if e == nil || q.count() != 0 {
				t.Fatalf("unacknowledged intent sent: %v calls=%d", e, q.count())
			}
		})
	}
}
func TestCreatorCannotCompensateInFlightReplay(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	for _, red := range []bool{false, true} {
		for _, creator := range []string{"unused", "rejected"} {
			t.Run(fmt.Sprintf("%v/%s", red, creator), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				d, ss, _ := safetyFixture(t)
				entered, release := make(chan struct{}), make(chan struct{})
				var calls atomic.Int32
				q := &journalBarrierQueue{enter: func() {
					if calls.Add(1) == 1 {
						close(entered)
						<-release
					}
				}}
				d.Enqueuer = q
				a, e := safetyPrepare(ctx, d, red, "concurrent")
				if e != nil {
					t.Fatal(e)
				}
				b, e := safetyPrepare(ctx, d, red, "concurrent")
				if e != nil {
					t.Fatal(e)
				}
				done := make(chan error, 1)
				go func() { _, e := b.submit(ctx); done <- e }()
				safetyWait(t, ctx, entered, "RPC with durable intent")
				if creator == "rejected" {
					q.set(testSubmissionRefusal{errors.New("this call rejected")})
					_, _ = a.submit(ctx)
				}
				a.finalize(ctx)
				ss.mu.Lock()
				ends := ss.ends
				ss.mu.Unlock()
				if ends != 0 {
					close(release)
					t.Fatal("abandoned in-flight replay")
				}
				q.set(nil)
				close(release)
				if e = safetyWait(t, ctx, done, "accepted sibling"); e != nil {
					t.Fatal(e)
				}
				b.finalize(ctx)
				ss.mu.Lock()
				defer ss.mu.Unlock()
				if ss.ends != 0 || ss.active == "" {
					t.Fatal("accepted session abandoned")
				}
			})
		}
	}
}
func TestDurableCleanupAcknowledgementsReachFreshRedispatch(t *testing.T) {
	for _, phase := range []string{"durable_acks", "operator_ack", "restore_ack_without_end_intent", "operator_restore_ack_without_end_intent"} {
		operator := phase == "operator_ack"
		t.Run(phase, func(t *testing.T) {
			d, ss, q := safetyFixture(t)
			p, e := safetyPrepare(t.Context(), d, true, "ack-progress")
			if e != nil {
				t.Fatal(e)
			}
			_ = p
			store := admissionstore.New(filepath.Join(d.ProjectRoot, "safety.db"))
			db, e := sql.Open("sqlite", filepath.Join(d.ProjectRoot, "safety.db"))
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = db.Close() }()
			var runID string
			if e = db.QueryRow("SELECT run_id FROM dispatch_admissions WHERE operation_key=?", "ack-progress").Scan(&runID); e != nil {
				t.Fatal(e)
			}
			v, e := store.InspectRecovery(t.Context(), admissionstore.RecoverySelector{Key: "ack-progress", RunID: runID}, "test")
			if e != nil {
				t.Fatal(e)
			}
			r := v.Record
			f, e := openReceiptScenario(t.Context(), store, r, q)
			if e != nil {
				t.Fatal(e)
			}
			reason, actor := "daemon redispatch with model model", hostproto.RedispatchClaimant
			if _, e = f.apply(t.Context(), daemonproto.DispatchLifecycleCommand{Kind: "reopen", Reason: &reason, Actor: &actor}, true); e != nil {
				t.Fatal(e)
			}
			if sealed, e := store.SealGuardedUnused(t.Context(), r, f.epoch); e != nil || !sealed {
				t.Fatalf("unexposed rejection not sealed: %v", e)
			}
			if _, e = f.apply(t.Context(), daemonproto.DispatchLifecycleCommand{Kind: "seal_rejected"}, true); e != nil {
				t.Fatal(e)
			}
			reason = "daemon redispatch rejected; restored escalated status"
			restore, e := f.apply(cleanupContext(t), daemonproto.DispatchLifecycleCommand{Kind: "restore", Reason: &reason, Actor: &actor}, false)
			if e != nil {
				t.Fatal(e)
			}

			if phase == "operator_restore_ack_without_end_intent" {
				sel := admissionstore.RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
				v, e = store.InspectRecovery(t.Context(), sel, "operator")
				if e != nil {
					t.Fatal(e)
				}
				v, e = store.BeginRecovery(t.Context(), sel, "operator", v.Plan)
				if e != nil {
					t.Fatal(e)
				}
				_, e = store.CompleteRecovery(t.Context(), sel, "operator", admissionstore.RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, ProviderNamespace: q.receiptProvider().Namespace, Reason: "restore independently verified", Reference: "provider audit", ClientsStopped: true, RequestsDrained: true, EscalationPending: true, Effects: map[string]admissionstore.RecoveryFact{"restore": {ID: restore.ID, Digest: restore.Digest, Result: "applied"}}})
				if e != nil {
					t.Fatal(e)
				}
			} else if e = f.read(t.Context()); e != nil {
				t.Fatal(e)
			}
			if phase != "restore_ack_without_end_intent" && phase != "operator_restore_ack_without_end_intent" {
				// Exact reconciliation state machine: session closure and abandon receipt co-commit, even when the host acknowledgment is lost.
				if _, e = f.apply(cleanupContext(t), daemonproto.DispatchLifecycleCommand{Kind: "abandon"}, !operator); e != nil {
					t.Fatal(e)
				}
				if operator {
					retry, e := safetyPrepare(t.Context(), d, true, "ack-progress")
					if e != nil {
						t.Fatal(e)
					}
					reconciled, e := retry.submit(t.Context())
					retry.finalize(t.Context())
					// Exact reconciliation state machine: terminal receipt recovery advances automatically, without a manual ack or a second End.
					if e != nil || reconciled.run == r.Run.RunID || reconciled.session == r.SessionRef || ss.ends != 1 || q.count() != 1 {
						t.Fatalf("lost abandon ack not reconciled: %+v err=%v ends=%d calls=%d", reconciled, e, ss.ends, q.count())
					}
				}

			}

			retry, e := safetyPrepare(t.Context(), d, true, "ack-progress")
			if e != nil {
				t.Fatal(e)
			}
			out, e := retry.submit(t.Context())
			if e != nil || out.run == r.Run.RunID || out.session == r.SessionRef || q.count() != 1 || ss.ends != 1 {
				t.Fatalf("no fresh progress: %+v %v calls=%d ends=%d", out, e, q.count(), ss.ends)
			}
		})
	}
}

func cleanupContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestRecoveryGenerationFencesPreparedLifecycleHandle(t *testing.T) {
	d, ss, q := safetyFixture(t)
	stale, e := safetyPrepare(t.Context(), d, true, "recovery-fence")
	if e != nil {
		t.Fatal(e)
	}
	submitStale, e := safetyPrepare(t.Context(), d, true, "recovery-fence")
	if e != nil {
		t.Fatal(e)
	}
	store := admissionstore.New(filepath.Join(d.ProjectRoot, "safety.db"))
	db, e := sql.Open("sqlite", filepath.Join(d.ProjectRoot, "safety.db"))
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = db.Close() }()
	var run string
	if e = db.QueryRow("SELECT run_id FROM dispatch_admissions WHERE operation_key='recovery-fence'").Scan(&run); e != nil {
		t.Fatal(e)
	}
	sel := admissionstore.RecoverySelector{Key: "recovery-fence", RunID: run}
	view, e := store.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	reason, actor := "retry", "daemon:redispatch"
	effect, _, e := grantFixtureEffect(t.Context(), store, view.Record, q, daemonproto.DispatchLifecycleCommand{Kind: "reopen", Reason: &reason, Actor: &actor})
	if e != nil {
		t.Fatal(e)
	}
	view, e = store.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	view, e = store.BeginRecovery(t.Context(), sel, "operator", view.Plan)
	if e != nil {
		t.Fatal(e)
	}
	_, e = store.CompleteRecovery(t.Context(), sel, "operator", admissionstore.RecoveryEvidence{Version: 1, RecoveryID: view.Submission.RecoveryID, Generation: view.Submission.Generation, Plan: view.Plan, ProviderNamespace: view.Submission.Namespace, Reason: "request drained without effect", Reference: "provider audit", ClientsStopped: true, RequestsDrained: true, Effects: map[string]admissionstore.RecoveryFact{"reopen": {ID: effect.ID, Digest: effect.Digest, Result: "not_applied"}}})
	if e != nil {
		t.Fatal(e)
	}
	stale.finalize(t.Context())
	afterFinalize, e := store.ReadSubmission(t.Context(), view.Record)
	if e != nil || afterFinalize.Sealed {
		t.Fatalf("stale finalization sealed recovered candidate: %+v %v", afterFinalize, e)
	}
	if _, e = submitStale.submit(t.Context()); !errors.Is(e, dispatch.ErrOccurrenceNeedsRecovery) {
		t.Fatalf("stale lifecycle handle admitted: %v", e)
	}
	probe := d.Hydration.Lifecycle.(*redispatchProbe)
	for _, effect := range probe.effects {
		if effect == "reopen" {
			t.Fatal("stale lifecycle entry")
		}
	}
	fresh, e := safetyPrepare(t.Context(), d, true, "recovery-fence")
	if e != nil {
		t.Fatal(e)
	}
	out, e := fresh.submit(t.Context())
	if e != nil || q.count() != 1 || out.run != run || out.session != view.Record.SessionRef || ss.ends != 0 {
		t.Fatalf("current recovery generation cannot progress: %v calls=%d", e, q.count())
	}
}

func TestAcceptedResolutionRecoveryNeverCompensatesOrResubmits(t *testing.T) {
	d, ss, q := safetyFixture(t)
	probe := d.Hydration.Lifecycle.(*redispatchProbe)
	probe.resolveErr = errors.New("resolution acknowledgement lost")
	p, e := safetyPrepare(t.Context(), d, true, "accepted-resolution")
	if e != nil {
		t.Fatal(e)
	}
	first, e := p.submit(t.Context())
	if !errors.Is(e, dispatch.ErrOccurrenceNeedsRecovery) || q.count() != 1 {
		t.Fatal(first, e)
	}
	store := admissionstore.New(filepath.Join(d.ProjectRoot, "safety.db"))
	sel := admissionstore.RecoverySelector{Key: first.key, RunID: first.run}
	v, e := store.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	effect := v.Submission.Effects["resolve"]
	v, e = store.BeginRecovery(t.Context(), sel, "operator", v.Plan)
	if e != nil {
		t.Fatal(e)
	}
	_, e = store.CompleteRecovery(t.Context(), sel, "operator", admissionstore.RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, ProviderNamespace: v.Submission.Namespace, Reason: "resolution verified applied", Reference: "provider audit", ClientsStopped: true, RequestsDrained: true, Effects: map[string]admissionstore.RecoveryFact{"resolve": {ID: effect.ID, Digest: effect.Digest, Result: "applied"}}})
	if e != nil {
		t.Fatal(e)
	}
	probe.escalationID = "newer-pending-occurrence"
	retry, e := safetyPrepare(t.Context(), d, true, "accepted-resolution")
	if e != nil {
		t.Fatal(e)
	}
	again, e := retry.submit(t.Context())
	if e != nil || again.run != first.run || q.count() != 1 || ss.ends != 0 {
		t.Fatalf("accepted recovery changed ownership: %+v %v", again, e)
	}
	resolves := 0
	for _, effect := range probe.effects {
		if effect == "resolve" {
			resolves++
		}
		if effect == "restore" {
			t.Fatal("accepted work restored")
		}
	}
	if resolves != 1 {
		t.Fatal("acknowledged resolve repeated", resolves)
	}
}
func TestAppliedReopenRecoveryContinuesLiveOriginalSession(t *testing.T) {
	d, ss, q := safetyFixture(t)
	probe := d.Hydration.Lifecycle.(*redispatchProbe)
	q.receiptProviderFor(q).Hooks.After = func(_ context.Context, method string) error {
		if method == daemonproto.MethodDispatchLifecycleApply {
			return dispatch.ErrOccurrenceNeedsRecovery
		}
		return nil
	}
	p, e := safetyPrepare(t.Context(), d, true, "reopen-recovery")
	if e != nil {
		t.Fatal(e)
	}
	first, e := p.submit(t.Context())
	if !errors.Is(e, dispatch.ErrOccurrenceNeedsRecovery) || q.count() != 0 {
		t.Fatal(first, e)
	}
	store := admissionstore.New(filepath.Join(d.ProjectRoot, "safety.db"))
	sel := admissionstore.RecoverySelector{Key: first.key, RunID: first.run}
	v, e := store.InspectRecovery(t.Context(), sel, "operator")
	if e != nil {
		t.Fatal(e)
	}
	effect := v.Submission.Effects["reopen"]
	v, e = store.BeginRecovery(t.Context(), sel, "operator", v.Plan)
	if e != nil {
		t.Fatal(e)
	}
	evidence := admissionstore.RecoveryEvidence{Version: 1, RecoveryID: v.Submission.RecoveryID, Generation: v.Submission.Generation, Plan: v.Plan, ProviderNamespace: v.Submission.Namespace, Reason: "task working and original session live", Reference: "provider audit", ClientsStopped: true, RequestsDrained: true, Effects: map[string]admissionstore.RecoveryFact{"reopen": {ID: effect.ID, Digest: effect.Digest, Result: "applied"}}}
	if _, e = store.CompleteRecovery(t.Context(), sel, "operator", evidence); e == nil {
		t.Fatal("unverified live session accepted")
	}
	evidence.SessionLive = true
	if _, e = store.CompleteRecovery(t.Context(), sel, "operator", evidence); e != nil {
		t.Fatal(e)
	}
	q.receiptProvider().Hooks.After = nil
	retry, e := safetyPrepare(t.Context(), d, true, "reopen-recovery")
	if e != nil {
		t.Fatal(e)
	}
	again, e := retry.submit(t.Context())
	if e != nil || again.run != first.run || again.session != first.session || q.count() != 1 || ss.ends != 0 {
		t.Fatalf("reopen recovery lost live run: %+v %v", again, e)
	}
	reopens := 0
	for _, effect := range probe.effects {
		if effect == "reopen" {
			reopens++
		}
	}
	if reopens != 1 {
		t.Fatal("reopen repeated", reopens)
	}
}

type missingTaskBarrier struct {
	dispatch.DispatchLifecycle
	entered, release chan struct{}
	armed            atomic.Bool
}

func (b *missingTaskBarrier) Get(ctx context.Context, id string) (*dispatch.DispatchTask, error) {
	if b.armed.Load() {
		close(b.entered)
		<-b.release
		return nil, nil
	}
	return b.DispatchLifecycle.Get(ctx, id)
}
func TestMissingUnattemptedReplayCannotRejectConcurrentExposure(t *testing.T) {
	shrinkDispatchCleanupGrace(t)
	t.Run("serialized-unexposed", func(t *testing.T) {
		d, ss, q := safetyFixture(t)
		q.set(context.DeadlineExceeded)
		barrier := &missingTaskBarrier{DispatchLifecycle: d.Hydration.Lifecycle, entered: make(chan struct{}), release: make(chan struct{})}
		d.Hydration.Lifecycle = barrier
		a, e := safetyPrepare(t.Context(), d, false, "missing-task-race")
		if e != nil {
			t.Fatal(e)
		}
		b, e := safetyPrepare(t.Context(), d, false, "missing-task-race")
		if e != nil {
			t.Fatal(e)
		}
		barrier.armed.Store(true)
		type result struct {
			out safetyResult
			err error
		}
		done := make(chan result, 1)
		go func() { out, e := b.submit(t.Context()); done <- result{out, e} }()
		<-barrier.entered
		if _, e = a.submit(t.Context()); !errors.Is(e, context.DeadlineExceeded) {
			close(barrier.release)
			t.Fatal(e)
		}
		close(barrier.release)
		r := <-done
		b.finalize(t.Context())
		// Exact reconciliation state machine: serialized host reads prevent exposure, so the empty invocation ledger permits conditional cleanup.
		if r.err == nil || r.out.status != "enqueue_rejected" || ss.ends != 1 || q.count() != 0 {
			t.Fatalf("concurrent exposure misclassified or abandoned: %+v %v ends=%d calls=%d", r.out, r.err, ss.ends, q.count())
		}
	})
	t.Run("earlier-unknown-exposure", func(t *testing.T) {
		d, ss, q := safetyFixture(t)
		q.set(context.DeadlineExceeded)
		first, e := safetyPrepare(t.Context(), d, false, "earlier-exposure")
		if e != nil {
			t.Fatal(e)
		}
		original, e := first.submit(t.Context())
		first.finalize(t.Context())
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatal(e)
		}
		d.Hydration.Lifecycle.(*redispatchProbe).missing = true
		q.set(testSubmissionRefusal{errors.New("task missing at provider")})
		replay, e := safetyPrepare(t.Context(), d, false, "earlier-exposure")
		if e != nil {
			t.Fatal(e)
		}
		out, e := replay.submit(t.Context())
		replay.finalize(t.Context())
		// Exact reconciliation state machine: actual unknown exposure cannot be erased by a later missing-task rejection.
		if e == nil || out.status != "submission_unknown" || out.run != original.run || out.session != original.session || ss.ends != 0 || q.count() != 2 {
			t.Fatalf("unknown exposure erased: first=%+v replay=%+v err=%v ends=%d calls=%d", original, out, e, ss.ends, q.count())
		}
	})
}

func TestFinalizedPreparedHandleCannotSubmit(t *testing.T) {
	for _, red := range []bool{false, true} {
		t.Run(fmt.Sprint(red), func(t *testing.T) {
			d, _, q := safetyFixture(t)
			p, e := safetyPrepare(t.Context(), d, red, "finalized")
			if e != nil {
				t.Fatal(e)
			}
			p.finalize(t.Context())
			_, e = p.submit(t.Context())
			if e == nil || !strings.Contains(e.Error(), "already attempted or finalized") || q.count() != 0 {
				t.Fatalf("finalized handle reentered submission: %v calls=%d", e, q.count())
			}
		})
	}
}
