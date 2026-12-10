package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"

	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_PreparationPublicationFailures(t *testing.T) {
	for _, tc := range []struct {
		name, method              string
		delivered, deadline, hold bool
	}{
		{"reserve_known_unsent", daemonproto.MethodSchedulerDispatchTransfer, false, false, false},
		{"reserve_reply_lost", daemonproto.MethodSchedulerDispatchTransfer, true, false, false},
		{"preparation_deadline", daemonproto.MethodSchedulerDispatchTransfer, false, true, false},
		{"transfer_possible_send", daemonproto.MethodSchedulerDispatchTransfer, false, false, true},
		{"transfer_reply_lost", daemonproto.MethodSchedulerDispatchTransfer, true, false, true},
		{"transfer_source_expired", daemonproto.MethodSchedulerDispatchTransfer, false, false, true},
		{"transfer_deadline", daemonproto.MethodSchedulerDispatchTransfer, false, true, true},
		{"submission_possible_send", hostproto.MethodEnqueue, false, false, true},
		{"acceptance_reply_lost", hostproto.MethodEnqueue, true, false, true},
		{"submission_deadline", hostproto.MethodEnqueue, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "publication failure matrix")
			h := newSchedulerHostFixture(t, f)
			h.deps.PreparationTimeout = 5 * time.Second
			pass := t.Context()
			var timer *fixtureTimer
			if tc.deadline {
				h.deps.PreparationTimeout = time.Second
				timer = newFixtureTimer(t, "dispatch-preparation", time.Second)
				pass = timer.attach(pass, "dispatch-reconcile", "dispatch-detached-cleanup")
			}
			observedDeadline := false
			hit := false
			var captured json.RawMessage
			var selected daemonproto.SchedulerLeaseResult
			invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				next := func() (json.RawMessage, error) {
					r, e := h.registry.HandleRequest(ctx, "failure-matrix", "daemon", method, raw)
					if e == nil && method == daemonproto.MethodSchedulerLease {
						selected, e = daemonproto.DecodeSchedulerLeaseResult(r)
					}
					return r, schedulerResponseEvidence(e)
				}
				isPreparation := false
				if method == daemonproto.MethodSchedulerDispatchTransfer {
					transfer, e := daemonproto.DecodeSchedulerDispatchTransferParams(raw)
					if e != nil {
						return nil, e
					}
					isPreparation = transfer.Preparation != nil
				}
				wantsPreparation := tc.name == "reserve_known_unsent" || tc.name == "reserve_reply_lost" || tc.name == "preparation_deadline"
				if method != tc.method || hit || method == daemonproto.MethodSchedulerDispatchTransfer && isPreparation != wantsPreparation {
					return next()
				}
				hit = true
				captured = append(json.RawMessage(nil), raw...)
				if tc.delivered {
					if _, e := next(); e != nil {
						return nil, e
					}
				}
				if tc.deadline {
					deadline, ok := ctx.Deadline()
					if !ok {
						t.Fatal("failure phase lacks its deadline")
					}
					if !errors.Is(timer.expire(ctx), context.DeadlineExceeded) || timer.now().Before(deadline) {
						t.Fatal("failure phase did not observe deadline expiry")
					}
					observedDeadline = true
					return nil, ctx.Err()
				}
				return nil, errors.New("transport delivery unavailable")
			}
			h.queue = mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			err := h.producer(t).Pass(pass)
			if tc.deadline && !observedDeadline {
				t.Fatal("selected failure callback did not reach its deadline")
			}
			if err == nil || !hit {
				t.Fatalf("missing selected failure: hit=%v err=%v", hit, err)
			}
			slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil {
				t.Fatal(e)
			}
			want := 0
			if tc.hold {
				want = 1
			}
			if len(slots) != want {
				t.Fatalf("capacity on return=%d want=%d err=%v", len(slots), want, err)
			}
			var queued, active int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil {
				t.Fatal(e)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM work_sessions WHERE task_id=? AND status='active'", task).Scan(&active); e != nil {
				t.Fatal(e)
			}
			if !tc.hold {
				f.assertLifecycle(t, task, "todo", "")
				if queued != 0 || active != 0 {
					t.Fatalf("safe failure leaked queue/session: %d/%d", queued, active)
				}
				cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
				if e = cold.producer(t).Pass(t.Context()); e != nil {
					t.Fatal(e)
				}
				retry, e := cold.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
				if e != nil || len(retry) != 1 || retry[0].Request.ReservationID == selected.ReservationID || retry[0].OccurrenceID != selected.OccurrenceID || retry[0].Key != selected.AdmissionKey {
					t.Fatalf("safe retry rotated occurrence or reused retired quota: %+v %v", retry, e)
				}
				if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_attempt=0", task).Scan(&queued); e != nil || queued != 1 {
					t.Fatalf("safe retry consumed a worker attempt or duplicated work: %d %v", queued, e)
				}
				return
			}
			old := slots[0]
			if old.RunID == "" || old.LeaseReceipt == nil {
				t.Fatal("uncertainty lost frozen run/acquisition")
			}
			if queued != 0 && (!tc.delivered || tc.method != hostproto.MethodEnqueue) {
				// The shared controller may settle this same occurrence after
				// Submit finishes, before consuming its original error result.
				// Require actual accepted evidence, never infer it from the row.
				record, err := h.deps.AdmissionJournal.SchedulerAdmission(t.Context(), old)
				if err != nil {
					t.Fatal(err)
				}
				state, err := h.deps.AdmissionJournal.ReadSubmission(t.Context(), record)
				if err != nil || state.Outcome != "accepted" || queued != 1 {
					t.Fatalf("unproved queue effect after uncertain delivery: queued=%d state=%+v error=%v", queued, state, err)
				}
				var run, key, status string
				var attempt int
				if err = f.store.DB().QueryRow("SELECT run_id,admission_key,status,run_attempt FROM task_queue WHERE task_id=?", task).Scan(&run, &key, &status, &attempt); err != nil || run != old.RunID || key != old.ProviderAdmissionKey || status != "pending" || attempt != 0 {
					t.Fatalf("settled uncertainty changed identity or ran work: %s %s %s %d %v", run, key, status, attempt, err)
				}
			}
			if tc.name == "transfer_source_expired" {
				if _, e = f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET expires_at=? WHERE authority_kind='task_execution' AND task_id=?", timefmt.Format(time.Now().UTC().Add(-time.Minute)), task); e != nil {
					t.Fatal(e)
				}
			}

			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e = cold.producer(t).Pass(t.Context()); e != nil {
				debug, readErr := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old.Request.ReservationID)
				t.Logf("original capacity after failed recovery: %+v err=%v", debug, readErr)
				debugActive, readErr := cold.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
				t.Logf("active capacity after failed recovery: %+v err=%v", debugActive, readErr)
				t.Fatalf("cold same-key recovery: %v (request=%s)", e, captured)
			}

			if tc.name == "transfer_source_expired" {
				retired, e := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old.Request.ReservationID)
				if e != nil || retired.RetiredAt == nil {
					t.Fatalf("expired unsubmitted source leaked capacity: %+v %v", retired, e)
				}
				active, e := cold.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
				if e != nil || len(active) != 1 || active[0].Request.ReservationID == old.Request.ReservationID || active[0].OccurrenceID != old.OccurrenceID || active[0].Key != old.Key || active[0].RunID == old.RunID {
					t.Fatalf("safe expiry did not re-enter through fresh quota: %+v %v", active, e)
				}
				if _, e = cold.registry.HandleRequest(t.Context(), "delayed-expired-transfer", "daemon", tc.method, captured); e == nil {
					t.Fatal("expired sealed candidate accepted delayed transfer")
				}
				if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 1 {
					t.Fatalf("expired recovery duplicated/lost worker run: %d %v", queued, e)
				}
				return
			}
			now, e := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old.Request.ReservationID)
			if e != nil || now.RunID != old.RunID || now.Key != old.Key || now.ProviderAdmissionKey != old.ProviderAdmissionKey {
				t.Fatalf("uncertainty rotated identity: %+v %v", now, e)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=?", task, old.RunID).Scan(&queued); e != nil || queued != 1 {
				t.Fatalf("same run not accepted exactly once: %d %v", queued, e)
			}
		})
	}
}

func TestSchedulerProducer_AcquireDeliveryFailures(t *testing.T) {
	for _, mode := range []string{"transport_before_delivery", "granted_reply_lost", "invalid_payload_reply"} {
		t.Run(mode, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "uncertain frontier delivery")
			h := newSchedulerHostFixture(t, f)
			hit := false
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method != daemonproto.MethodSchedulerLease || hit {
					r, e := h.registry.HandleRequest(ctx, "lease-failure", "daemon", method, raw)
					return r, schedulerResponseEvidence(e)
				}
				hit = true
				if mode == "transport_before_delivery" {
					return nil, errors.New("lease delivery unavailable")
				}
				r, e := h.registry.HandleRequest(ctx, "lease-failure", "daemon", method, raw)
				if e != nil {
					return r, schedulerResponseEvidence(e)
				}
				if mode == "invalid_payload_reply" {
					return json.RawMessage(`{"version":2,"state":"granted","grant":null}`), nil
				}
				return nil, errors.New("granted reply lost")
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			if e := h.producer(t).Pass(t.Context()); e == nil || !hit {
				t.Fatalf("missing lease failure: hit=%v err=%v", hit, e)
			}
			slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil || len(slots) != 1 || slots[0].LeaseReceipt != nil || slots[0].RunID != "" {
				t.Fatalf("unknown Lease lost original R: %+v %v", slots, e)
			}
			old := slots[0]
			var queued int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 0 {
				t.Fatalf("failed Lease started worker work: %d %v", queued, e)
			}
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e = cold.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			retired, e := cold.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old.Request.ReservationID)
			if e != nil || retired.RetiredAt == nil {
				t.Fatalf("cold same-R resolution did not retire exact uncertainty: %+v %v", retired, e)
			}
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 1 {
				t.Fatalf("cold resolution failed single publication: %d %v", queued, e)
			}
			canary := f.createTask(t, "delayed old Lease must not select")
			late, e := cold.backend(t).AcquireSchedulerLease(t.Context(), old.Request)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "transport_before_delivery" {
				if late.State != "sealed_no_grant" || late.Grant != nil {
					t.Fatalf("delayed unsent acquisition bypassed seal: %+v", late)
				}
			} else if late.Grant == nil || late.Grant.Item.Key != task || late.GrantState != "released" {
				t.Fatalf("delayed old grant regained selection: %+v", late)
			}
			f.assertLifecycle(t, canary, "todo", "")
		})
	}
}
