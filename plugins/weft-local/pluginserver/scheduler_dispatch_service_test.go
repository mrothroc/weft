package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

func schedulerServiceFixture(t *testing.T, delivery func(context.Context, string, json.RawMessage, mcp.DaemonInvoke) (json.RawMessage, error)) (*redispatchFixture, dispatch.Deps, daemonproto.SchedulerLeaseResult) {
	t.Helper()
	f, deps, request := schedulerUnleasedServiceFixture(t, delivery)
	return f, deps, schedulerProducerLeaseCall(t, f, request)
}

func schedulerUnleasedServiceFixture(t *testing.T, delivery func(context.Context, string, json.RawMessage, mcp.DaemonInvoke) (json.RawMessage, error)) (*redispatchFixture, dispatch.Deps, daemonproto.SchedulerLeaseParams) {
	t.Helper()
	return schedulerUnleasedServiceFixtureFor(t, newRedispatchFixture(t), delivery)
}

func schedulerUnleasedServiceFixtureFor(t *testing.T, f *redispatchFixture, delivery func(context.Context, string, json.RawMessage, mcp.DaemonInvoke) (json.RawMessage, error)) (*redispatchFixture, dispatch.Deps, daemonproto.SchedulerLeaseParams) {
	t.Helper()
	running := "in_progress"
	if _, err := f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &running}); err != nil {
		t.Fatal(err)
	}
	f.createTask(t, "Service pool handoff")
	root := f.store.WorkflowProjectRoot()
	resolver := fixtureresolver.ActiveAtRoot(t, root)
	plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plugin.Close() })
	registry := NewRegistry()
	RegisterPluginHandlers(registry, plugin)
	if _, err = RegisterDaemonSchedulerHandlers(registry, plugin); err != nil {
		t.Fatal(err)
	}
	invoke := func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		next := func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
			data, err := registry.HandleRequest(ctx, "service-handoff", "daemon", method, p)
			return data, schedulerResponseEvidence(err)
		}
		if delivery != nil {
			return delivery(ctx, method, p, next)
		}
		return next(ctx, method, p)
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
	journal := admissionstore.New(filepath.Join(root, "daemon.db"))
	request := schedulerProducerLeaseRequest(t, f, "service-reservation", "acquire")
	if _, _, err = journal.ReserveSchedulerCapacity(t.Context(), request, 1); err != nil {
		t.Fatal(err)
	}
	return f, dispatch.Deps{ProcessResolver: resolver, ProjectRoot: root, Enqueuer: queue, AdmissionJournal: journal, Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(f.store)}}, request
}

func TestSchedulerProducer_ServiceSubmissionRefusal(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, schedulerCorruptSubmission(t))
	p, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	out, err := p.Submit(t.Context())
	if err == nil || out.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("correlated refusal was not rejected: %+v %v", out, err)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
	var phase string
	var owns int
	if err = f.store.DB().QueryRow("SELECT phase,owns_task FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?", out.RunID).Scan(&phase, &owns); err != nil || phase != "rejected" || owns != 0 {
		t.Fatalf("refusal returned with submission hold: phase=%s owns=%d err=%v", phase, owns, err)
	}
	if n, err := deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), deps.ProjectRoot); err != nil || n != 0 {
		t.Fatalf("safe refusal did not retire quota before return: %d %v", n, err)
	}
}

func TestSchedulerProducer_ServicePoolHandoff(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	task, root, journal := selected.Grant.Item.Key, deps.ProjectRoot, deps.AdmissionJournal
	request := schedulerProducerLeaseRequest(t, f, "service-reservation", "acquire")
	service := dispatch.NewService(deps)
	type preparer interface {
		PrepareSchedulerDispatch(context.Context, dispatch.EnqueueInput, daemonproto.SchedulerLeaseResult, dispatch.ConfigSnapshot) (*dispatch.PreparedEnqueue, error)
	}
	port, ok := any(service).(preparer)
	if !ok {
		t.Fatal("Service has no scheduler frontier handoff")
	}
	prepared, err := port.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{TaskID: task, Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	out, err := prepared.Submit(t.Context())
	if err != nil {
		t.Fatalf("Service pool submission: %+v %v", out, err)
	}
	if out.SubmissionOutcome != dispatch.SubmissionAccepted || out.RunID == "" || out.AdmissionKey != selected.AdmissionKey {
		t.Fatalf("not the selected admitted run: %+v", out)
	}
	f.assertLifecycle(t, task, "todo", "")
	var count int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE run_id=? AND status='pending' AND run_attempt=0", out.RunID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("worker queue run missing: %d %v", count, err)
	}
	held, err := journal.ReadSchedulerCapacity(t.Context(), request.ReservationID)
	if err != nil || held.RunID != out.RunID || held.RetiredAt != nil {
		t.Fatalf("pool run lost durable quota: %+v %v", held, err)
	}
	// A new Service object retries the same admission without reusing consumed
	// selection authority or creating another worker run.
	again := dispatch.NewService(dispatch.Deps{ProjectRoot: root, Enqueuer: deps.Enqueuer, AdmissionJournal: admissionstore.New(filepath.Join(root, "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(f.store)}})
	replay, err := any(again).(preparer).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{TaskID: task, Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(t.Context())
	second, err := replay.Submit(t.Context())
	if err != nil || second.RunID != out.RunID {
		t.Fatalf("cold replay changed run: %+v %v", second, err)
	}
	if err = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&count); err != nil || count != 1 {
		t.Fatalf("replay submitted another run: %d %v", count, err)
	}
	canary := f.createTask(t, "frontier advances past accepted run")
	fresh := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "after-acceptance", "acquire"))
	if fresh.Grant == nil || fresh.Grant.Item.Key != canary {
		t.Fatalf("accepted pending run was selected again: %+v", fresh)
	}
	reached := false
	_, _, err = f.store.GrantSchedulerAcquisition(t.Context(), task, root, schedulerAgentID, time.Minute, time.Now, func(storage.Store) error {
		reached = true
		return errors.New("claim boundary reached")
	})
	if err == nil || reached {
		t.Fatalf("stale discovery reached Claim despite accepted scheduler run: reached=%v err=%v", reached, err)
	}
}

func TestSchedulerProducer_ServiceLostTransferReply(t *testing.T) {
	lost := false
	f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		result, err := next(ctx, method, raw)
		if schedulerOwnershipTransfer(t, method, raw) && err == nil && !lost {
			lost = true
			return nil, context.DeadlineExceeded
		}
		return result, err
	})
	first, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	if err == nil || !lost || out.SubmissionOutcome != dispatch.SubmissionUnknown {
		t.Fatalf("transfer delivery uncertainty lost: %+v %v", out, err)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
	if n, err := deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), deps.ProjectRoot); err != nil || n != 1 {
		t.Fatalf("unknown transfer retired capacity: %d %v", n, err)
	}
	// Native retained target evidence must recover without reauthorizing Source.
	replay, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer replay.FinalizeSession(t.Context())
	accepted, err := replay.Submit(t.Context())
	if err != nil || accepted.RunID != out.RunID || accepted.SubmissionOutcome != dispatch.SubmissionAccepted {
		t.Fatalf("lost transfer failed same-key recovery: %+v %v", accepted, err)
	}
	var n int
	if err = f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE effect_kind='scheduler_transfer'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("transfer duplicated: %d %v", n, err)
	}
}

func schedulerCorruptSubmission(t *testing.T) func(context.Context, string, json.RawMessage, mcp.DaemonInvoke) (json.RawMessage, error) {
	t.Helper()
	return func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if method != hostproto.MethodEnqueue {
			return next(ctx, method, raw)
		}
		// The real provider ingress refuses a damaged in-flight envelope before
		// mutation. Preserve its original strict response as transport evidence.
		var p hostproto.EnqueueParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		p.RequestDigest = strings.Repeat("f", 64)
		damaged, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		result, err := next(ctx, method, damaged)
		if err == nil {
			t.Fatal("damaged request accepted")
		}
		var pe *transport.ProtocolError
		if !errors.As(err, &pe) {
			return result, err
		}
		wire, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "refusal", Error: pe})
		if e != nil {
			return nil, e
		}
		pe.CaptureResponseErrorWire(wire, "refusal")
		safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
		pe.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
			var r transport.Response
			return jsonstrict.Decode(original, &r) == nil && r.Type == transport.TypeResponse && r.RequestID == id
		})
		return nil, safe
	}
}

func TestSchedulerProducer_ServiceRetiredOccurrenceReentry(t *testing.T) {
	reject := true
	corrupt := schedulerCorruptSubmission(t)
	f, deps, firstLease := schedulerServiceFixture(t, func(ctx context.Context, method string, raw json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
		if reject {
			return corrupt(ctx, method, raw, next)
		}
		return next(ctx, method, raw)
	})
	input := dispatch.EnqueueInput{Executor: "engine"}
	first, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), input, firstLease, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := first.Submit(t.Context())
	first.FinalizeSession(t.Context())
	if err == nil || out.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("first candidate was not safely rejected: %+v %v", out, err)
	}
	history, err := deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), firstLease.ReservationID)
	if err != nil || history.RetiredAt == nil || history.Settlement == nil {
		t.Fatalf("R1 not safely retired: %+v %v", history, err)
	}
	// B really selects a different occurrence in its own frontier window and
	// consumes the only quota before O retries. R1 is never a reusable ticket.
	release, err := f.store.CreateRelease(t.Context(), model.CreateRelease{ProjectID: f.projectID, Name: "capacity B", Status: "in_progress"})
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := f.taskSvc.Create(t.Context(), model.CreateTask{ProjectID: f.projectID, ReleaseID: release.ID, Title: "other occurrence", Status: "todo"}, activeReleaseFixtureApproval())
	if err != nil {
		t.Fatal(err)
	}
	rb := schedulerProducerLeaseRequest(t, f, "reservation-b", "acquire")
	rb.Window.IDs = []string{release.ID}
	rb.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(rb)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), rb, 1); err != nil {
		t.Fatal(err)
	}
	leaseB := schedulerProducerLeaseCall(t, f, rb)
	if leaseB.Grant == nil || leaseB.Grant.Item.Key != taskB.ID {
		t.Fatalf("B did not acquire quota: %+v", leaseB)
	}
	b, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), input, leaseB, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	r2request := schedulerProducerLeaseRequest(t, f, "reservation-r2", "acquire")
	if _, _, err = admissionstore.New(filepath.Join(deps.ProjectRoot, "daemon.db")).ReserveSchedulerCapacity(t.Context(), r2request, 1); !errors.Is(err, admissionstore.ErrSchedulerCapacity) {
		t.Fatalf("O reused retired R1 while B held N=1: %v", err)
	}
	if _, err = deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), r2request.ReservationID); !errors.Is(err, admissionstore.ErrNotFound) {
		t.Fatalf("blocked R2 became durable: %v", err)
	}
	if _, err = b.Submit(t.Context()); err == nil {
		t.Fatal("B was not refused")
	}
	b.FinalizeSession(t.Context())
	if _, _, err = deps.AdmissionJournal.ReserveSchedulerCapacity(t.Context(), r2request, 1); err != nil {
		t.Fatal(err)
	}
	r2lease := schedulerProducerLeaseCall(t, f, r2request)
	if r2lease.OccurrenceID != firstLease.OccurrenceID || r2lease.AdmissionKey != firstLease.AdmissionKey || r2lease.Grant.Acquisition == firstLease.Grant.Acquisition {
		t.Fatalf("retry did not retain O/Ks with fresh capture: %+v", r2lease)
	}
	reject = false
	replacement, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), input, r2lease, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.FinalizeSession(t.Context())
	accepted, err := replacement.Submit(t.Context())
	if err != nil || accepted.SubmissionOutcome != dispatch.SubmissionAccepted || accepted.RunID == out.RunID {
		t.Fatalf("safe occurrence retry did not publish a fresh candidate: %+v %v", accepted, err)
	}
	r2, err := deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), r2request.ReservationID)
	if err != nil || r2.RunID != accepted.RunID || r2.RetiredAt != nil {
		t.Fatalf("R2 not attached: %+v %v", r2, err)
	}
	// Delivery of R1's already acknowledged settlement cannot target R2.
	if _, err = deps.AdmissionJournal.RetireSchedulerCapacity(t.Context(), history, *history.Settlement); err != nil {
		t.Fatal(err)
	}
	current, err := deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), r2request.ReservationID)
	if err != nil || !reflect.DeepEqual(current, r2) {
		t.Fatalf("late R1 settlement touched R2: %+v %v", current, err)
	}
	old, err := deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), firstLease.ReservationID)
	if err != nil || !reflect.DeepEqual(old, history) {
		t.Fatalf("R1 history changed: %+v %v", old, err)
	}
}

// schedulerResponseEvidence traverses the real response-error framing for the
// in-process test transport. Production transport records this at its read edge.
func schedulerResponseEvidence(err error) error {
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.HasValidatedErrorEvidence() {
		return err
	}
	raw, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "scheduler-test-response", Error: pe})
	if e != nil {
		return e
	}
	pe.CaptureResponseErrorWire(raw, "scheduler-test-response")
	safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
	pe.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
		var response transport.Response
		return jsonstrict.Decode(original, &response) == nil && response.Type == transport.TypeResponse && response.RequestID == id
	})
	return safe
}
