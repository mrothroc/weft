package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_SourceRenewalNative(t *testing.T) {
	for _, loss := range []bool{false, true} {
		name := "renewed"
		if loss {
			name = "renewal_unavailable"
		}
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "selection renews while preparing")
			h := newSchedulerHostFixture(t, f)
			var hostNow atomic.Int64
			hostNow.Store(time.Now().UTC().UnixNano())
			renewed := make(chan struct{}, 1)
			lossCause := errors.New("renewal response unavailable")
			var transferred atomic.Bool
			var afterTransfer atomic.Int32
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerExtend && transferred.Load() {
					afterTransfer.Add(1)
				}
				if method == daemonproto.MethodSchedulerExtend && loss {
					return nil, lossCause
				}
				response, e := h.registry.HandleRequest(ctx, "source-maintenance", "daemon", method, raw)
				if e == nil && method == daemonproto.MethodSchedulerLease {
					lease, e := daemonproto.DecodeSchedulerLeaseResult(response)
					if e != nil {
						return nil, e
					}
					if lease.Grant != nil {
						hostNow.Store(lease.Grant.ExpiresAt.Add(-300 * time.Millisecond).UnixNano())
					}
				}
				if e == nil && method == daemonproto.MethodSchedulerExtend {
					select {
					case renewed <- struct{}{}:
					default:
					}
				}
				if e == nil && schedulerOwnershipTransfer(t, method, raw) {
					transferred.Store(true)
				}
				t.Logf("method=%s error=%v ctx=%v", method, e, ctx.Err())
				return response, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			h.deps.Now = func() time.Time { return time.Unix(0, hostNow.Load()).UTC() }
			h.deps.Hydration.Hydrator = schedulerRenewalHydrator{inner: h.deps.Hydration.Hydrator, renewed: renewed, loss: loss}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			e := h.producer(t).Pass(ctx)
			if afterTransfer.Load() != 0 {
				t.Fatalf("source renewed after transfer: %d", afterTransfer.Load())
			}
			n, readErr := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root)
			if readErr != nil {
				t.Fatal(readErr)
			}
			var queued int
			if readErr = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); readErr != nil {
				t.Fatal(readErr)
			}
			if loss {
				if e == nil || n != 0 || queued != 0 {
					t.Fatalf("source loss did not cancel/release exact unused selection: cap=%d queued=%d err=%v", n, queued, e)
				}
				f.assertLifecycle(t, task, "todo", "")
			} else {
				if e != nil || n != 1 || queued != 1 {
					t.Fatalf("renewed source did not submit: cap=%d queued=%d err=%v", n, queued, e)
				}
			}
		})
	}
}

type schedulerRenewalHydrator struct {
	inner   executor.Hydrator
	renewed <-chan struct{}
	loss    bool
}

func (h schedulerRenewalHydrator) Hydrate(ctx context.Context, values map[string]any) (*executor.Quest, error) {
	if h.loss {
		<-ctx.Done()
		return nil, context.Cause(ctx)
	}
	select {
	case <-h.renewed:
		return h.inner.Hydrate(ctx, values)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSchedulerProducer_SourceRenewalForeignPreparation(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	prepared, e := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	defer prepared.FinalizeSession(t.Context())
	var id string
	var raw []byte
	if e = f.store.DB().QueryRow("SELECT preparation_id,request FROM dispatch_session_reservations WHERE reservation_kind='work_session' AND task_id=? AND state IN ('reserved','bound')", selected.Grant.Item.Key).Scan(&id, &raw); e != nil {
		t.Fatal(e)
	}
	request, e := daemonproto.DecodeSchedulerDispatchPreparation(raw)
	if e != nil {
		t.Fatal(e)
	}
	request.Scheduler.Source.AcquisitionID = "foreign-acquisition"
	raw, e = json.Marshal(request)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.store.DB().Exec("UPDATE dispatch_session_reservations SET request=? WHERE preparation_id=?", raw, id); e != nil {
		t.Fatal(e)
	}
	backend := deps.Enqueuer.(dispatch.SchedulerBackend)
	if _, e = backend.ExtendSchedulerAcquisition(t.Context(), daemonproto.SchedulerExtendParams{Version: 1, Acquisition: selected.Grant.Acquisition, By: time.Minute}); e == nil {
		t.Fatal("foreign preparation exempted from source-renewal hold fence")
	}
}
