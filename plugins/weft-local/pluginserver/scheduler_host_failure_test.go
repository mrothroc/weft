package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_HostSubmissionFailure(t *testing.T) {
	for _, failure := range []string{"config_before_prepare", "strict_refusal", "accepted_reply_lost"} {
		t.Run(failure, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "submission failure")
			h := newSchedulerHostFixture(t, f)
			next := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				return h.registry.HandleRequest(ctx, "failure", "daemon", method, raw)
			}
			lost := false
			corrupt := schedulerCorruptSubmission(t)
			invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if failure == "strict_refusal" {
					return corrupt(ctx, method, raw, next)
				}
				response, err := next(ctx, method, raw)
				if failure == "accepted_reply_lost" && method == hostproto.MethodEnqueue && err == nil && !lost {
					lost = true
					return nil, context.DeadlineExceeded
				}
				return response, err
			}
			h.queue = mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			if failure == "config_before_prepare" {
				h.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
					return dispatch.ConfigSnapshot{}, errors.New("configuration source refused")
				}
			}
			err := h.producer(t).Pass(t.Context())
			if err == nil {
				t.Fatal("failure was hidden by producer pass")
			}
			n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root)
			if e != nil {
				t.Fatal(e)
			}
			var queued int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil {
				t.Fatal(e)
			}
			if failure != "accepted_reply_lost" {
				if n != 0 || queued != 0 {
					t.Fatalf("known failure returned with claim/quota exposure: cap=%d queue=%d error=%v", n, queued, err)
				}
				f.assertLifecycle(t, task, "todo", "")
				return
			}
			if !lost || n != 1 || queued != 1 {
				t.Fatalf("possible-Send lost accepted identity: lost=%v cap=%d queue=%d err=%v", lost, n, queued, err)
			}
			var run, key string
			if e = f.store.DB().QueryRow("SELECT run_id,admission_key FROM task_queue WHERE task_id=?", task).Scan(&run, &key); e != nil {
				t.Fatal(e)
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if err = cold.producer(t).Pass(t.Context()); err != nil {
				t.Fatalf("same-key acceptance recovery: %v", err)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, run, key).Scan(&queued); e != nil || queued != 1 {
				t.Fatalf("recovery rotated accepted run/key: %d %v", queued, e)
			}
			// Public projection must still report the original accepted pair, not the
			// host-local occurrence key in the provider-key field.
			p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: func() string {
				c, e := cold.backend(t).SchedulerDispatchContract(t.Context())
				if e != nil {
					t.Fatal(e)
				}
				return c.ProviderNamespace
			}(), RepoRoot: h.root, RunID: run, Limit: 1}
			result, e := cold.backend(t).ReconcileSchedulerDispatch(t.Context(), p)
			if e != nil || len(result.Observations) != 1 || result.Observations[0].Identity.ProviderAdmissionKey != key {
				t.Fatalf("recovered Kp changed: %+v %v", result, e)
			}
		})
	}
}
