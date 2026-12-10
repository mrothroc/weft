package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func schedulerProducerLeaseRequest(t *testing.T, f *redispatchFixture, id, action string) daemonproto.SchedulerLeaseParams {
	t.Helper()
	contract, err := f.store.SchedulerLifecycleContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	p := daemonproto.SchedulerLeaseParams{Version: 2, Action: action, ReservationID: id, ProviderNamespace: contract.ProviderNamespace, RepoRoot: f.store.WorkflowProjectRoot(), ProducerID: "producer-a", Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}}
	p.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func schedulerProducerLeaseCall(t *testing.T, f *redispatchFixture, p daemonproto.SchedulerLeaseParams) daemonproto.SchedulerLeaseResult {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.backend.handleLease(t.Context(), raw)
	if err != nil {
		t.Fatalf("v2 %s failed: %v", p.Action, err)
	}
	decoded, err := daemonproto.DecodeSchedulerLifecycleResponse(daemonproto.MethodSchedulerLease, p, result)
	if err != nil {
		t.Fatalf("invalid correlated result %s: %v", result, err)
	}
	return decoded.(daemonproto.SchedulerLeaseResult)
}
func TestSchedulerProducer_LeaseResolution(t *testing.T) {
	for _, arm := range []string{"resolve_before_acquire", "lost_no_work_reply", "acquire_before_resolve"} {
		t.Run(arm, func(t *testing.T) {
			f := newRedispatchFixture(t)
			p := schedulerProducerLeaseRequest(t, f, "reservation-old", "resolve")
			var task string
			if arm == "acquire_before_resolve" {
				task = f.createTask(t, "granted original")
				p.Action = "acquire"
			}
			if arm == "lost_no_work_reply" {
				p.Action = "acquire"
			}
			original := schedulerProducerLeaseCall(t, f, p)
			if arm == "acquire_before_resolve" {
				if original.State != "granted" || original.Grant == nil || original.Grant.Item.Key != task || original.GrantState != "ready" {
					t.Fatalf("missing durable hydrated grant: %+v", original)
				}
			} else if original.State != "sealed_no_grant" || original.Grant != nil {
				t.Fatalf("no durable negative: %+v", original)
			}
			p.Action = "resolve"
			resolved := schedulerProducerLeaseCall(t, f, p)
			if !reflect.DeepEqual(resolved, original) {
				t.Fatalf("resolution changed original result: old=%+v new=%+v", original, resolved)
			}
			canary := f.createTask(t, "late delivery canary")
			p.Action = "acquire"
			delayed := schedulerProducerLeaseCall(t, f, p)
			if !reflect.DeepEqual(delayed, original) {
				t.Fatal("delayed request was re-granted", delayed)
			}
			f.assertLifecycle(t, canary, "todo", "")
			fresh := schedulerProducerLeaseRequest(t, f, "reservation-new", "acquire")
			next := schedulerProducerLeaseCall(t, f, fresh)
			if next.State != "granted" || next.Grant == nil || next.Grant.Item.Key != canary {
				t.Fatalf("fresh reservation did not progress: %+v", next)
			}
			var kind string
			if err := f.store.DB().QueryRow("SELECT reservation_kind FROM dispatch_session_reservations WHERE preparation_id=?", p.ReservationID).Scan(&kind); err != nil || kind != "scheduler_lease" {
				t.Fatalf("wrong durable owner/kind %q %v", kind, err)
			}
			bad := p
			bad.Window.IDs = []string{"changed-scope"}
			var err error
			bad.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(bad)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(bad)
			if _, err := f.backend.handleLease(t.Context(), raw); err == nil {
				t.Fatal("changed same-R binding accepted")
			}
		})
	}
}

func TestSchedulerProducer_LeaseResolutionDelayedWriter(t *testing.T) {
	var observed *producerDiscoveryBarrier
	f, _ := recoveryFixture(t, func(s *pluginsqlite.SQLiteStore) storage.Store {
		observed = &producerDiscoveryBarrier{SQLiteStore: s, ready: make(chan struct{}), release: make(chan struct{})}
		return observed
	})
	id := f.createTask(t, "delayed writer canary")
	old := schedulerProducerLeaseRequest(t, f, "old-delayed", "acquire")
	result := make(chan []byte, 1)
	fail := make(chan error, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	go func() { value, e := f.backend.handleLease(ctx, raw); result <- value; fail <- e }()
	select {
	case <-observed.ready:
	case <-ctx.Done():
		t.Fatal("discovery barrier not reached", ctx.Err())
	}
	old.Action = "resolve"
	second := producerSecondConnection(t, f)
	sealed := schedulerProducerLeaseCall(t, second, old)
	if sealed.State != "sealed_no_grant" {
		t.Fatal(sealed)
	}
	// The fresh reservation uses the freed grant opportunity before old delivery.
	fresh := schedulerProducerLeaseRequest(t, f, "fresh-after-seal", "acquire")
	granted := schedulerProducerLeaseCall(t, second, fresh)
	if granted.Grant == nil || granted.Grant.Item.Key != id {
		t.Fatalf("fresh reservation did not claim canary: %+v", granted)
	}
	before := fencingHeadAcquisition(t, f, id)
	lateCanary := f.createTask(t, "ready canary after quota reuse")
	close(observed.release)
	select {
	case value := <-result:
		if err := <-fail; err != nil {
			t.Fatal(err)
		}
		decoded, err := daemonproto.DecodeSchedulerLeaseResult(value)
		if err != nil || !reflect.DeepEqual(decoded, sealed) {
			t.Fatalf("late acquire escaped negative fence: %s %v", value, err)
		}
	case <-ctx.Done():
		t.Fatal("delayed acquire did not join", ctx.Err())
	}
	if after := fencingHeadAcquisition(t, f, id); after != before {
		t.Fatalf("old R changed fresh grant: %+v -> %+v", before, after)
	}
	f.assertLifecycle(t, lateCanary, model.TaskStatusTodo, "")
	var count int
	if err := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_session_reservations WHERE reservation_kind='scheduler_lease' AND state='granted'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("late claim/grant count=%d err=%v", count, err)
	}
}

type producerDiscoveryBarrier struct {
	*pluginsqlite.SQLiteStore
	once    atomic.Bool
	ready   chan struct{}
	release chan struct{}
}

func (s *producerDiscoveryBarrier) ListTasksForReleases(ctx context.Context, ids []string) ([]model.Task, error) {
	tasks, err := s.SQLiteStore.ListTasksForReleases(ctx, ids)
	if err != nil {
		return nil, err
	}
	if s.once.CompareAndSwap(false, true) {
		close(s.ready)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return tasks, nil
}
func TestSchedulerProducer_LeaseResolutionProviderRestart(t *testing.T) {
	f := newRedispatchFixture(t)
	p := schedulerProducerLeaseRequest(t, f, "lost-no-work", "acquire")
	sealed := schedulerProducerLeaseCall(t, f, p)
	root := f.store.WorkflowProjectRoot()
	if err := f.plugin.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := pluginsqlite.New(filepath.Join(root, "test.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(reopened), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(); err != nil {
			t.Error(err)
		}
	})
	backend, err := newDaemonSchedulerBackend(plugin)
	if err != nil {
		t.Fatal(err)
	}
	f.store = reopened
	f.plugin = plugin
	f.backend = backend
	f.taskSvc = service.NewTaskService(service.DepsFromFullStore(reopened))
	id := f.createTask(t, "new work after provider restart")
	p.Action = "resolve"
	if got := schedulerProducerLeaseCall(t, f, p); !reflect.DeepEqual(got, sealed) {
		t.Fatalf("restart lost original negative: %+v", got)
	}
	p.Action = "acquire"
	if got := schedulerProducerLeaseCall(t, f, p); !reflect.DeepEqual(got, sealed) {
		t.Fatalf("restart reopened negative R: %+v", got)
	}
	f.assertLifecycle(t, id, model.TaskStatusTodo, "")
	fresh := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "fresh-restarted", "acquire"))
	if fresh.Grant == nil || fresh.Grant.Item.Key != id {
		t.Fatalf("fresh grant did not progress after restart: %+v", fresh)
	}
}

func TestSchedulerProducer_LeaseResolutionReleasedGrant(t *testing.T) {
	f := newRedispatchFixture(t)
	id := f.createTask(t, "same occurrence after safe selection release")
	request := schedulerProducerLeaseRequest(t, f, "released-old", "acquire")
	old := schedulerProducerLeaseCall(t, f, request)
	if _, err := f.backend.queue.UpdateAcquisition(t.Context(), old.Grant.Acquisition, daemonproto.MethodSchedulerNack, 0); err != nil {
		t.Fatal(err)
	}
	request.Action = "resolve"
	resolved := schedulerProducerLeaseCall(t, f, request)
	if resolved.State != "granted" || resolved.GrantState != "released" || !reflect.DeepEqual(resolved.Grant, old.Grant) || resolved.OccurrenceID != old.OccurrenceID || resolved.AdmissionKey != old.AdmissionKey {
		t.Fatalf("old R lost original ended capture: %+v", resolved)
	}
	fresh := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "released-fresh", "acquire"))
	if fresh.Grant == nil || fresh.Grant.Item.Key != id || fresh.OccurrenceID != old.OccurrenceID || fresh.AdmissionKey != old.AdmissionKey || fresh.Grant.Acquisition == old.Grant.Acquisition || fresh.Grant.Attempt <= old.Grant.Attempt {
		t.Fatalf("fresh R did not preserve occurrence/new acquisition: %+v", fresh)
	}
	current := fencingHeadAcquisition(t, f, id)
	request.Action = "acquire"
	replay := schedulerProducerLeaseCall(t, f, request)
	if replay.GrantState != "released" || !reflect.DeepEqual(replay.Grant, old.Grant) {
		t.Fatalf("old R reactivated: %+v", replay)
	}
	if after := fencingHeadAcquisition(t, f, id); after != current {
		t.Fatal("old R changed successor capture")
	}
}

func TestSchedulerProducer_LeaseResolutionSkipsForeignHold(t *testing.T) {
	f := newRedispatchFixture(t)
	first, err := f.taskSvc.Create(t.Context(), model.CreateTask{ProjectID: f.projectID, ReleaseID: f.releaseID, Title: "higher priority foreign preparation", Status: string(model.TaskStatusTodo), Priority: "critical"}, activeReleaseFixtureApproval())
	if err != nil {
		t.Fatal(err)
	}
	next := f.createTask(t, "eligible after foreign hold")
	request := schedulerProducerLeaseRequest(t, f, "skip-foreign", "acquire")
	reservation, err := f.store.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "foreign-preparation", ExpectedProviderNamespace: request.ProviderNamespace, Begin: daemonproto.DispatchSessionBegin{TaskID: first.ID, RepoRoot: request.RepoRoot, AgentID: "other-owner", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
	if err != nil {
		t.Fatal(err)
	}
	grant := schedulerProducerLeaseCall(t, f, request)
	if grant.Grant == nil || grant.Grant.Item.Key != next {
		t.Fatalf("foreign hold starved eligible frontier work: %+v", grant)
	}
	f.assertLifecycle(t, first.ID, model.TaskStatusTodo, "")
	var state, session string
	if err := f.store.DB().QueryRow("SELECT state,session_id FROM dispatch_session_reservations WHERE preparation_id=?", reservation.PreparationID).Scan(&state, &session); err != nil || state != "reserved" || session != reservation.SessionID {
		t.Fatalf("foreign preparation changed: %s %s %v", state, session, err)
	}
}

func TestSchedulerProducer_LeaseResolutionExpiryTruth(t *testing.T) {
	f := newRedispatchFixture(t)
	f.createTask(t, "finite selection grant")
	var mu sync.Mutex
	now := time.Now().UTC()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	queue, err := f.plugin.NewSchedulerQueueProvider(f.backend.claimer, schedulerAgentID, time.Minute, 0, weftlocal.WithSchedulerLeaseClock(clock), weftlocal.WithSchedulerTaskService(f.backend.taskSvc))
	if err != nil {
		t.Fatal(err)
	}
	f.backend.queue.Stop()
	f.backend.queue = queue
	request := schedulerProducerLeaseRequest(t, f, "finite-original", "acquire")
	original := schedulerProducerLeaseCall(t, f, request)
	renewed, err := f.backend.queue.UpdateAcquisition(t.Context(), original.Grant.Acquisition, daemonproto.MethodSchedulerExtend, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = original.Grant.ExpiresAt.Add(time.Nanosecond)
	mu.Unlock()
	request.Action = "resolve"
	live := schedulerProducerLeaseCall(t, f, request)
	if live.GrantState != "ready" || !live.Grant.ExpiresAt.Equal(original.Grant.ExpiresAt) {
		t.Fatalf("resolution changed original expiry or ignored renewal: %+v", live)
	}
	mu.Lock()
	now = renewed.Add(time.Nanosecond)
	mu.Unlock()
	expired := schedulerProducerLeaseCall(t, f, request)
	if expired.State != "granted" || expired.GrantState != "expired" || !reflect.DeepEqual(expired.Grant, original.Grant) {
		t.Fatalf("expiry was misreported as release or a new grant: %+v", expired)
	}
	f.assertLifecycle(t, original.Grant.Item.Key, model.TaskStatusClaimed, schedulerAgentID)
}

func producerSecondConnection(t *testing.T, original *redispatchFixture) *redispatchFixture {
	t.Helper()
	var path string
	if err := original.store.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
		t.Fatal(err)
	}
	root := original.store.WorkflowProjectRoot()
	store, err := pluginsqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(); err != nil {
			t.Error(err)
		}
	})
	backend, err := newDaemonSchedulerBackend(plugin)
	if err != nil {
		t.Fatal(err)
	}
	copied := *original
	copied.store = store
	copied.plugin = plugin
	copied.backend = backend
	copied.taskSvc = service.NewTaskService(service.DepsFromFullStore(store))
	return &copied
}

func TestSchedulerProducer_LeaseResolutionWindowCanonical(t *testing.T) {
	f := newRedispatchFixture(t)
	request := schedulerProducerLeaseRequest(t, f, "empty-window", "acquire")
	request.Window.IDs = []string{}
	var err error
	request.RequestDigest, err = daemonproto.SchedulerLeaseRequestDigest(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	explicit := strings.Replace(string(raw), `"window":{}`, `"window":{"ids":[]}`, 1)
	if explicit == string(raw) {
		t.Fatal("fixture did not send explicit empty ids")
	}
	var original daemonproto.SchedulerLeaseResult
	for attempt := 0; attempt < 2; attempt++ {
		result, err := f.backend.handleLease(t.Context(), json.RawMessage(explicit))
		if err != nil {
			t.Fatalf("same raw empty window refused on attempt %d: %v", attempt, err)
		}
		decoded, err := daemonproto.DecodeSchedulerLeaseResult(result)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			original = decoded
		} else if !reflect.DeepEqual(decoded, original) {
			t.Fatal("empty window replay changed receipt")
		}
	}
}

type producerFailedHydrator struct{}

func (producerFailedHydrator) Hydrate(context.Context, map[string]any) (*executor.Quest, error) {
	return nil, errors.New("fixture hydration unavailable")
}
func TestSchedulerProducer_LeaseResolutionPayloadPending(t *testing.T) {
	f := newRedispatchFixture(t)
	id := f.createTask(t, "recover exact capture despite failed hydration")
	f.backend.hydrator = producerFailedHydrator{}
	request := schedulerProducerLeaseRequest(t, f, "pending-payload", "acquire")
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.backend.handleLease(t.Context(), raw); err == nil {
		t.Fatal("unhydrated acquire reported ready success")
	}
	var receipt []byte
	if err = f.store.DB().QueryRow("SELECT scheduler_receipt FROM dispatch_session_reservations WHERE preparation_id=?", request.ReservationID).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	committed, err := daemonproto.DecodeSchedulerLeaseResult(receipt)
	if err != nil || committed.GrantState != "payload_pending" {
		t.Fatalf("grant capture was not persisted before hydration: %s %v", receipt, err)
	}
	request.Action = "resolve"
	recovered := schedulerProducerLeaseCall(t, f, request)
	if recovered.State != "granted" || recovered.GrantState != "payload_pending" || !reflect.DeepEqual(recovered.Grant, committed.Grant) {
		t.Fatalf("resolve lost pending capture: %+v", recovered)
	}
	if _, err = f.backend.queue.UpdateAcquisition(t.Context(), recovered.Grant.Acquisition, daemonproto.MethodSchedulerNack, 0); err != nil {
		t.Fatal("exact pending capture could not be released", err)
	}
	f.assertLifecycle(t, id, model.TaskStatusTodo, "")
	ended := schedulerProducerLeaseCall(t, f, request)
	if ended.GrantState != "released" || !reflect.DeepEqual(ended.Grant, recovered.Grant) {
		t.Fatalf("pending capture was regranted or changed: %+v", ended)
	}
}
