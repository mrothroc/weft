package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/runstate"
)

func TestProvisionalAdmissionPublishesExactOccurrence(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	other := openPool(t, root, nil)
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, other, reg)
	req := enqueueInput("provisional")
	req.RequiredEngine = "engine"
	run, err := s.BeginAdmission(t.Context(), req)
	if err != nil || run.Status != "provisional" {
		t.Fatalf("begin admission = %q, %v", run.Status, err)
	}
	if run.RowKey == run.RunID {
		t.Fatal("worker queue token aliases the run ID published in runner events")
	}
	retry := req
	retry.RunID = "discarded-candidate"
	if got, err := other.BeginAdmission(t.Context(), retry); err != nil || !reflect.DeepEqual(got, run) {
		t.Fatalf("exact admission retry changed occurrence: %v", err)
	}
	retry.Request = []byte("changed")
	if _, err := other.BeginAdmission(t.Context(), retry); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed frozen admission payload = %v", err)
	}
	if _, err := other.AcquireNext(t.Context(), offerRequest(reg, "poll")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("provisional admission was eligible: %v", err)
	}
	ref := run.AdmissionRef()
	bad := ref
	bad.Digest += "-changed"
	if _, err := other.PublishAdmission(t.Context(), bad); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed publication = %v", err)
	}
	result, err := other.PublishAdmission(t.Context(), ref)
	if err != nil || result.Status != "pending" {
		t.Fatalf("publish = %q, %v", result.Status, err)
	}
	offer, err := s.AcquireNext(t.Context(), offerRequest(reg, "poll"))
	if err != nil || offer.Run.RowKey != run.RowKey {
		t.Fatalf("published admission did not lease: %v", err)
	}
	for _, lookup := range []func() (Run, error){
		func() (Run, error) { return other.InspectOccurrence(t.Context(), ref.Key) },
		func() (Run, error) { return other.InspectToken(t.Context(), run.RowKey) },
		func() (Run, error) { return other.PublishAdmission(t.Context(), ref) },
	} {
		if got, err := lookup(); err != nil || got.RowKey != run.RowKey || got.Status != "leased" {
			t.Fatalf("admission inspection or exact replay = %q %q, %v", got.RowKey, got.Status, err)
		}
	}
	if rows, err := other.InspectTask(t.Context(), req.TaskRef); err != nil || len(rows) != 1 || rows[0].RowKey != run.RowKey {
		t.Fatalf("task inspection = %d runs, %v", len(rows), err)
	}
	if _, err := other.InspectToken(t.Context(), offer.Grant.LeaseToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("inspection accepted internal token: %v", err)
	}
}

func TestCoordinatedOperationsReplayAndFenceSiblingOccurrences(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	first, second := openPool(t, root, nil), openPool(t, root, nil)
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, first, reg)
	run := enqueueRouted(t, first, "blocked", "fleet", "engine", 1)
	sibling := enqueueRouted(t, first, "sibling", "local", "engine", 1)
	req := OperationRequest{RowKey: run.RowKey, Kind: "adopt", Key: "one", Payload: []byte("frozen")}
	if v, err := second.InspectOperation(ctx, req); err != nil || v.Result.State != OperationAbsent {
		t.Fatalf("absent inspection = %q, %v", v.Result.State, err)
	}
	result := OperationResult{State: OperationCancelled, Payload: []byte("owner cancellation receipt")}
	if _, err := second.SettleOperation(ctx, req, result); !errors.Is(err, ErrNotFound) {
		t.Fatalf("settled absent operation: %v", err)
	}
	pending, err := first.BeginOperation(ctx, req)
	if err != nil || pending.Result.State != OperationPending || pending.Digest == "" {
		t.Fatalf("operation intent = %q, %v", pending.Result.State, err)
	}
	if replay, err := second.BeginOperation(ctx, req); err != nil || !equalOperationRecord(pending, replay) {
		t.Fatalf("pending retry = %v", err)
	}
	changed := req
	changed.Payload = []byte("changed")
	if _, err := second.BeginOperation(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed operation = %v", err)
	}
	if list, err := second.ListUnsettled(ctx); err != nil || len(list) != 1 || !equalOperationRecord(list[0], pending) {
		t.Fatalf("pending list = %d, %v", len(list), err)
	}
	if _, err := second.AcquireNext(ctx, offerRequest(reg, "poll")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unresolved operation did not fence sibling: %v", err)
	}
	settled, err := second.SettleOperation(ctx, req, result)
	if err != nil || !reflect.DeepEqual(settled.Result, result) {
		t.Fatalf("cancel receipt = %+v, %v", settled.Result, err)
	}
	if retry, err := first.SettleOperation(ctx, req, result); err != nil || !equalOperationRecord(retry, settled) {
		t.Fatalf("exact cancellation retry = %v", err)
	}
	if replay, err := second.BeginOperation(ctx, req); err != nil || replay.Result.State != OperationCancelled {
		t.Fatalf("cancelled intent reopened: %v", err)
	}
	if _, err := first.SettleOperation(ctx, req, OperationResult{State: OperationApplied}); !errors.Is(err, ErrConflict) {
		t.Fatalf("delayed consumption after cancellation = %v", err)
	}
	if list, err := first.ListUnsettled(ctx); err != nil || len(list) != 0 {
		t.Fatalf("settled operation still pending: %d, %v", len(list), err)
	}
	if got, err := first.AcquireNext(ctx, offerRequest(reg, "poll")); err != nil || got.Run.RowKey != sibling.RowKey {
		t.Fatalf("settlement did not unblock sibling: %v", err)
	}
	for _, state := range []OperationState{OperationApplied, OperationRefused} {
		req.Key = string(state)
		if _, err := first.BeginOperation(ctx, req); err != nil {
			t.Fatal(err)
		}
		if got, err := second.SettleOperation(ctx, req, OperationResult{State: state}); err != nil || got.Result.State != state {
			t.Fatalf("settlement %q = %q, %v", state, got.Result.State, err)
		}
	}
}

func equalOperationRecord(a, b OperationRecord) bool {
	if a.Digest != b.Digest || a.Result.State != b.Result.State ||
		!reflect.DeepEqual(a.Result.Payload, b.Result.Payload) {
		return false
	}
	left, right := a.Request, b.Request
	if left.RowKey != right.RowKey || left.Kind != right.Kind || left.Key != right.Key ||
		!reflect.DeepEqual(left.Payload, right.Payload) {
		return false
	}
	if left.Execution == nil || right.Execution == nil {
		return left.Execution == nil && right.Execution == nil
	}
	return left.Execution.WorkerSession == right.Execution.WorkerSession &&
		left.Execution.Binding.Equal(right.Execution.Binding)
}

func TestRunStateApplyOnUsesCallerTransaction(t *testing.T) {
	root := projectRoot(t)
	pool := openPool(t, root, nil)
	store := runstate.New(filepath.Join(root, ".weft", "daemon.db"))
	if err := store.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := executor.RunStateContext{
		ScopeID: "scope", Subject: executor.RunStateSubject{Owner: "owner", Store: "store"},
		AuthorRef: "author", ExecutionID: "execution",
		Workflow: executor.RunStateWorkflow{Name: "workflow", SHA256: "hash"},
		Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: testTime, Placement: "pool",
			Lease: executor.LeaseRef{Token: "token", Generation: "1"}},
	}
	writer, err := runstate.NewWriter(store, c, executor.MutationAuthorityFunc(func(context.Context, executor.RunStateOperation, executor.RunStateCommit) error {
		t.Fatal("caller-owned transaction opened the provider mutation path")
		return nil
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, ExecutionID: c.ExecutionID})
	rollback := errors.New("rollback requested by caller")
	m := executor.RunStateMutation{Kind: "init"}
	apply := func(finish error) error {
		return pool.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
			if _, err := writer.ApplyOn(t.Context(), conn, 0, m); !errors.Is(err, executor.ErrContinuityBindingMismatch) {
				t.Fatalf("missing binding admitted: %v", err)
			}
			receipt, err := writer.ApplyOn(ctx, conn, 0, m)
			if err != nil || receipt.Revision != 1 || receipt.Digest != executor.RunStateMutationDigest(0, m) {
				t.Fatalf("caller-transaction receipt = %+v, %v", receipt, err)
			}
			if _, err := writer.ApplyOn(ctx, conn, 0, m); !errors.Is(err, runstate.ErrConflict) {
				t.Fatalf("stale revision = %v", err)
			}
			return finish
		})
	}
	if err := apply(rollback); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if _, err := writer.Load(ctx, c.Run.RunID); !errors.Is(err, runstate.ErrNotFound) {
		t.Fatalf("rollback kept run state: %v", err)
	}
	if err := apply(nil); err != nil {
		t.Fatal(err)
	}
	if state, err := writer.Load(ctx, c.Run.RunID); err != nil || state.Revision != 1 {
		t.Fatalf("committed state = %d, %v", state.Revision, err)
	}
}

func mustOffer(t *testing.T, s *Store, reg Registration, key string) Offer {
	t.Helper()
	offer, err := s.AcquireNext(t.Context(), offerRequest(reg, key))
	if err != nil {
		t.Fatalf("offer %s: %v", key, err)
	}
	return offer
}

func TestDeclineAndAbortRetireExactOffers(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	now := testTime
	s := openPool(t, root, func() time.Time { return now })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	run := enqueueRouted(t, s, "retire", "local", "engine", 1)
	old := mustOffer(t, s, reg, "old")
	ref := old.ExecutionRef(root)
	for name, change := range map[string]func(*ExecutionRef){
		"execution":  func(r *ExecutionRef) { r.Binding.ExecutionID += "-changed" },
		"attempt":    func(r *ExecutionRef) { r.Binding.Run.Attempt++ },
		"session":    func(r *ExecutionRef) { r.SessionInstance += "-changed" },
		"run":        func(r *ExecutionRef) { r.Binding.Run.RunID += "-changed" },
		"generation": func(r *ExecutionRef) { r.Binding.Lease.Generation = "2" },
	} {
		t.Run(name, func(t *testing.T) {
			wrong := ref
			change(&wrong)
			if err := s.Decline(t.Context(), wrong); !errors.Is(err, ErrStaleGrant) {
				t.Fatalf("wrong exact binding could decline: %v", err)
			}
		})
	}
	now = now.Add(20 * time.Millisecond)
	if err := s.Decline(ctx, ref); err != nil {
		t.Fatalf("decline: %v", err)
	}
	if grant, err := s.GetGrant(ctx, run.RunID, old.Grant.Generation); err != nil || grant.ExpiresAt != timefmt.Format(now) {
		t.Fatalf("decline did not shorten visible expiry: %q, %v", grant.ExpiresAt, err)
	}
	fresh := mustOffer(t, s, reg, "fresh")
	next := fresh.ExecutionRef(root)
	if ref.Binding.Lease.Token != next.Binding.Lease.Token || next.Binding.Lease.Token != run.RowKey ||
		old.Grant.LeaseToken == fresh.Grant.LeaseToken || fresh.Grant.Generation != old.Grant.Generation+1 ||
		fresh.Grant.Attempt != old.Grant.Attempt+1 || next.Binding.ExecutionID == ref.Binding.ExecutionID {
		t.Fatal("regrant must retain queue token and replace exact acquisition identity")
	}
	if err := s.Decline(ctx, ref); !errors.Is(err, ErrStaleGrant) {
		t.Fatalf("stale decline = %v", err)
	}
	if _, err := s.RenewExecution(ctx, ref, "renew-old", time.Minute); !errors.Is(err, ErrStaleGrant) {
		t.Fatalf("stale renewal = %v", err)
	}
	intent := OperationRequest{RowKey: run.RowKey, Kind: "reclaim", Key: "intent", Execution: &next}
	if _, err := s.BeginOperation(ctx, intent); err != nil {
		t.Fatal(err)
	}
	abort := AbortRequest{ExecutionRef: next, OperationKey: "abandon"}
	if err := s.Abort(ctx, abort); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("abort discarded unresolved operation: %v", err)
	}
	abort.Operation, abort.Resolution = &intent, OperationResult{State: OperationRefused, Payload: []byte("definitive refusal")}
	for range 2 {
		if err := s.Abort(ctx, abort); err != nil {
			t.Fatalf("exact abort: %v", err)
		}
	}
	if list, err := s.ListUnsettled(ctx); err != nil || len(list) != 0 {
		t.Fatalf("abort did not close intent: %d, %v", len(list), err)
	}
	if grant, err := s.GetGrant(ctx, run.RunID, fresh.Grant.Generation); err != nil || grant.RetiredAt != timefmt.Format(now) {
		t.Fatalf("abort did not retire grant: %q, %v", grant.RetiredAt, err)
	}
	third := mustOffer(t, s, reg, "third")
	if err := s.AckExecution(ctx, third.ExecutionRef(root)); err != nil {
		t.Fatal(err)
	}
	if err := s.Decline(ctx, third.ExecutionRef(root)); !errors.Is(err, ErrConflict) {
		t.Fatalf("decline after ack = %v", err)
	}
}

func TestTerminalKindsShareOneSlotPerAcquisition(t *testing.T) {
	for kind, status := range map[TerminalKind]string{
		TerminalComplete: "completed", TerminalFail: "failed", TerminalEscalate: "failed", TerminalSchedulerCancel: "cancelled",
	} {
		t.Run(string(kind), func(t *testing.T) {
			root := projectRoot(t)
			first, second := openPool(t, root, nil), openPool(t, root, nil)
			reg := testRegistration(root, "worker", 1)
			registerPoolWorker(t, first, reg)
			run := enqueueRouted(t, first, "terminal", "local", "engine", 1)
			offer := mustOffer(t, first, reg, "lease")
			req := TerminalRequest{ExecutionRef: offer.ExecutionRef(root), Kind: kind, OperationKey: "terminal", Result: []byte("result")}
			switch kind {
			case TerminalComplete:
				req.ResultRef = &executor.WorkspaceResultRef{Branch: "retained"}
			case TerminalEscalate:
				req.EscalationID = "decision"
			}
			got, err := first.SettleTerminal(t.Context(), req)
			if err != nil || got.Kind != kind || got.Status != status || got.EscalationID != req.EscalationID ||
				!reflect.DeepEqual(got.ResultRef, req.ResultRef) {
				t.Fatalf("terminal receipt = %+v, %v", got, err)
			}
			replay, err := second.SettleTerminal(t.Context(), req)
			if err != nil || !reflect.DeepEqual(replay, got) {
				t.Fatalf("exact terminal retry = %+v, %v", replay, err)
			}
			inspected, err := second.InspectTerminal(t.Context(), run.RowKey, offer.Grant.Generation)
			if err != nil || !reflect.DeepEqual(inspected, got) {
				t.Fatalf("terminal inspection = %+v, %v", inspected, err)
			}
			changed := req
			changed.Result = []byte("changed")
			if _, err := second.SettleTerminal(t.Context(), changed); !errors.Is(err, ErrConflict) {
				t.Fatalf("terminal payload change = %v", err)
			}
			other := TerminalRequest{ExecutionRef: req.ExecutionRef, Kind: TerminalFail, OperationKey: "another"}
			if kind == TerminalFail {
				other.Kind = TerminalComplete
			}
			if _, err := second.SettleTerminal(t.Context(), other); !errors.Is(err, ErrConflict) {
				t.Fatalf("second terminal kind used the same slot: %v", err)
			}
			if grant, err := second.GetGrant(t.Context(), run.RunID, offer.Grant.Generation); err != nil || grant.RetiredAt == "" {
				t.Fatalf("terminal grant did not retire: %v", err)
			}
			enqueueRouted(t, second, "next", "local", "engine", 1)
			mustOffer(t, first, reg, "next")
		})
	}
}

func TestPendingCancellationExcludesDelayedConsumption(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	first, second := openPool(t, root, nil), openPool(t, root, nil)
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, first, reg)
	run := enqueueRouted(t, first, "cancel", "local", "engine", 1)
	sibling := enqueueRouted(t, first, "sibling", "fleet", "engine", 1)
	cancellation := PendingCancellation{AdmissionRef: run.AdmissionRef(), OperationKey: "scheduler"}
	wrong := cancellation
	wrong.ExpectedGeneration++
	if _, err := first.CancelPending(ctx, wrong); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending generation mismatch = %v", err)
	}
	intent := OperationRequest{RowKey: sibling.RowKey, Kind: "adopt", Key: "other-run"}
	if _, err := second.BeginOperation(ctx, intent); err != nil {
		t.Fatal(err)
	}
	if _, err := first.CancelPending(ctx, cancellation); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("pending cancellation overtook sibling intent: %v", err)
	}
	if _, err := second.SettleOperation(ctx, intent, OperationResult{State: OperationCancelled}); err != nil {
		t.Fatal(err)
	}
	receipt, err := first.CancelPending(ctx, cancellation)
	if err != nil || receipt.Status != "cancelled" || receipt.Kind != TerminalSchedulerCancel {
		t.Fatalf("cancel pending = %+v, %v", receipt, err)
	}
	if got, err := second.CancelPending(ctx, cancellation); err != nil || !reflect.DeepEqual(got, receipt) {
		t.Fatalf("cancel pending replay = %+v, %v", got, err)
	}
	if _, err := second.AcquireNext(ctx, offerRequest(reg, "poll")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delayed consumption got cancelled occurrence: %v", err)
	}
	intent.RowKey = run.RowKey
	if _, err := second.BeginOperation(ctx, intent); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled occurrence admitted a delayed effect: %v", err)
	}
}

func TestEnteredLossKeepsCapacityUntilDrainProof(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	now := testTime
	s := openPool(t, root, func() time.Time { return now })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	run := enqueueRouted(t, s, "entered", "local", "engine", 1)
	offer := mustOffer(t, s, reg, "first")
	ref := offer.ExecutionRef(root)
	if err := s.AckExecution(ctx, ref); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatalf("record loss: %v", err)
	}
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "blocked")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unknown drain freed worker capacity: %v", err)
	}
	other := testRegistration(root, "other", 1)
	registerPoolWorker(t, s, other)
	if _, err := s.AcquireNext(ctx, offerRequest(other, "blocked")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("entered loss without proof allowed regrant: %v", err)
	}
	drained := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossExpired, drained); err != nil {
		t.Fatalf("record drain: %v", err)
	}
	if next := mustOffer(t, s, other, "regrant"); next.Run.RowKey != run.RowKey || next.Grant.Generation != 2 {
		t.Fatal("drained acquisition did not allow exact successor")
	}
}

func TestLegacyEnqueueCannotBypassRoutedAdmission(t *testing.T) {
	s := openPool(t, projectRoot(t), nil)
	req := enqueueInput("unpublished")
	req.RequiredEngine = "engine"
	if _, err := s.Enqueue(t.Context(), req); !errors.Is(err, ErrInvalid) {
		t.Fatalf("legacy enqueue accepted a routed admission without publication: %v", err)
	}
}

func TestLossFencesLiveGrantWhileEffectIsUnresolved(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	s := openPool(t, root, func() time.Time { return testTime })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	run := enqueueRouted(t, s, "unresolved", "local", "engine", 1)
	offer := mustOffer(t, s, reg, "before-loss")
	ref := offer.ExecutionRef(root)
	intent := OperationRequest{RowKey: run.RowKey, Kind: "adoption", Key: "one", Execution: &ref}
	if _, err := s.BeginOperation(ctx, intent); err != nil {
		t.Fatal(err)
	}
	drain := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, drain); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("loss released capacity before pending effect settled: %v", err)
	}
	if _, err := s.RenewExecution(ctx, ref, "after-loss", time.Minute); !errors.Is(err, ErrStaleGrant) {
		t.Fatalf("pending intent prevented immediate authority fence: %v", err)
	}
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "blocked")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("capacity freed while adoption outcome was unresolved: %v", err)
	}
	if _, err := s.SettleOperation(ctx, intent, OperationResult{State: OperationCancelled}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, drain); err != nil {
		t.Fatalf("replayed loss could not retire after settlement: %v", err)
	}
	if next := mustOffer(t, s, reg, "after-loss"); next.Grant.Generation != 2 {
		t.Fatalf("after settled loss, next generation=%d", next.Grant.Generation)
	}
}

func TestSchedulerCancelExpiredEnteredGrantRetainsCapacity(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	now := testTime
	s := openPool(t, root, func() time.Time { return now })
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, s, reg)
	run := enqueueRouted(t, s, "expired-cancel", "local", "engine", 1)
	offer := mustOffer(t, s, reg, "before-cancel")
	ref := offer.ExecutionRef(root)
	if err := s.AckExecution(ctx, ref); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	receipt, err := s.SettleTerminal(ctx, TerminalRequest{
		ExecutionRef: ref, Kind: TerminalSchedulerCancel, OperationKey: "scheduler",
	})
	if err != nil || !receipt.CapacityHeld || receipt.Status != "cancelled" {
		t.Fatalf("expired scheduler cancellation = %+v, %v", receipt, err)
	}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, executor.DrainEvidence{State: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcquireNext(ctx, offerRequest(reg, "blocked")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled but unproven grant freed capacity: %v", err)
	}
	proof := executor.DrainEvidence{State: "proven_drained", Reason: executor.DrainReasonNoEngineLaunch}
	if err := s.RecordLoss(ctx, ref, executor.LeaseLossCancelled, proof); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetRun(ctx, run.RowKey); err != nil || got.Status != "cancelled" {
		t.Fatalf("settling drain changed terminal status: %q, %v", got.Status, err)
	}
	next := enqueueRouted(t, s, "after-cancel", "local", "engine", 1)
	if got := mustOffer(t, s, reg, "after-cancel"); got.Run.RowKey != next.RowKey {
		t.Fatal("drain settlement did not release capacity")
	}
}
