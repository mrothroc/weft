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

func TestSchedulerProducer_CancelContinuesAfterHandleAdvance(t *testing.T) {
	for _, successor := range []bool{false, true} {
		name := "same_run"
		if successor {
			name = "successor_refused"
		}
		t.Run(name, func(t *testing.T) {
			failEnqueue, failCancel := true, true
			cancels := []daemonproto.SchedulerDispatchCancelParams{}
			f, deps, selected := schedulerServiceFixture(t, func(ctx context.Context, method string, p json.RawMessage, next mcp.DaemonInvoke) (json.RawMessage, error) {
				if method == hostproto.MethodEnqueue && failEnqueue {
					return nil, errors.New("enqueue delivery unknown")
				}
				if method == daemonproto.MethodSchedulerDispatchCancel {
					request, err := daemonproto.DecodeSchedulerDispatchCancelParams(p)
					if err != nil {
						return nil, err
					}
					cancels = append(cancels, request)
					if failCancel {
						return nil, errors.New("cancel delivery unknown before provider apply")
					}
				}
				return next(ctx, method, p)
			})
			s := dispatch.NewService(deps)
			p, err := s.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			defer p.FinalizeSession(t.Context())
			if _, err := p.Submit(t.Context()); err == nil {
				t.Fatal("enqueue uncertainty not injected")
			}
			if handled, err := s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key); !handled || err == nil {
				t.Fatalf("cancel uncertainty not injected: %v %v", handled, err)
			}
			if len(cancels) != 1 || cancels[0].Target == nil {
				t.Fatalf("H1 intent missing: %+v", cancels)
			}
			h1 := cancels[0]
			failEnqueue = false
			backend := deps.Enqueuer.(dispatch.SchedulerBackend)
			contract, err := s.SchedulerContract(t.Context(), backend)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.ReconcileScheduler(t.Context(), backend, contract); err != nil {
				t.Fatal(err)
			}
			slots, err := deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), deps.ProjectRoot)
			if err != nil || len(slots) != 1 {
				t.Fatalf("recovery slot: %v %v", slots, err)
			}
			record, err := deps.AdmissionJournal.SchedulerAdmission(t.Context(), slots[0])
			if err != nil {
				t.Fatal(err)
			}
			h2, err := deps.AdmissionJournal.CurrentProviderTarget(t.Context(), record)
			if err != nil {
				t.Fatal(err)
			}
			if h2.Binding != h1.Target.Binding || h2.Handle == h1.Target.Handle {
				t.Fatalf("recovery did not advance only the handle: %+v %+v", h1.Target, h2)
			}
			if successor {
				// A different run under the same stable occurrence is still a successor,
				// not an eligible continuation of this frozen cancellation.
				changed := h1
				changed.Target = &h2
				copy := h2
				copy.Binding.RunID = "successor-run"
				changed.Target = &copy
				changed.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(changed)
				if err != nil {
					t.Fatal(err)
				}
				changed.EffectID = "scheduler-cancel:" + changed.CommandDigest
				if err := deps.AdmissionJournal.RememberSchedulerCancellation(t.Context(), record, changed); err == nil {
					t.Fatal("successor run accepted as a continuation")
				}
				f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
				return
			}
			failCancel = false
			if handled, err := s.CancelSchedulerTask(t.Context(), selected.Grant.Item.Key); !handled || err != nil {
				t.Fatalf("same-run cancellation stranded after H1->H2: %v %v", handled, err)
			}
			if len(cancels) != 2 || cancels[1].Origin != h1.Origin || cancels[1].Target.Binding != h1.Target.Binding || cancels[1].Target.Handle == h1.Target.Handle {
				t.Fatalf("retry retargeted occurrence/run or failed to advance: %+v", cancels)
			}
			f.assertLifecycle(t, selected.Grant.Item.Key, "cancelled", "")
			var status string
			if err := f.store.DB().QueryRow("SELECT status FROM task_queue WHERE run_id=?", h2.Binding.RunID).Scan(&status); err != nil || status != "failed" {
				t.Fatalf("continued cancellation left the accepted run executable: status=%s err=%v", status, err)
			}
			state, err := deps.AdmissionJournal.ReadSubmission(t.Context(), record)
			if err != nil {
				t.Fatal(err)
			}
			if state.Effects["scheduler_cancel:"+h1.EffectID].ID != h1.EffectID {
				t.Fatal("H1 intent history was discarded")
			}
		})
	}
}
