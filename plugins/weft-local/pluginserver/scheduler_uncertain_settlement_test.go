package pluginserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
)

func TestSchedulerProducer_AcceptedSettlementFailure(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "accepted settlement unavailable")
	h := newSchedulerHostFixture(t, f)
	accepted := false
	blocked := false
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
		if accepted && method == daemonproto.MethodDispatchLifecycleRead {
			blocked = true
			return nil, errors.New("receipt read unavailable")
		}
		r, e := h.registry.HandleRequest(ctx, "accepted-settlement", "daemon", method, p)
		if method == hostproto.MethodEnqueue && e == nil {
			accepted = true
		}
		return r, schedulerResponseEvidence(e)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	if e := h.producer(t).Pass(t.Context()); e == nil || !accepted || !blocked {
		t.Fatalf("missing accepted settlement error: accepted=%v blocked=%v error=%v", accepted, blocked, e)
	}
	var run, key string
	if e := f.store.DB().QueryRow("SELECT run_id,admission_key FROM task_queue WHERE task_id=?", task).Scan(&run, &key); e != nil {
		t.Fatal(e)
	}
	slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if e != nil || len(slots) != 1 || slots[0].RunID != run || slots[0].ProviderAdmissionKey != key {
		t.Fatalf("accepted settlement lost durable ownership: %+v %v", slots, e)
	}
	cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
	if e = cold.producer(t).Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	var count int
	if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, run, key).Scan(&count); e != nil || count != 1 {
		t.Fatalf("accepted settlement rotated identity: %d %v", count, e)
	}
}

func TestSchedulerProducer_DetachedSelectionCleanup(t *testing.T) {
	for _, name := range []string{"live", "cancelled", "expired"} {
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "detached selection cleanup")
			h := newSchedulerHostFixture(t, f)
			values := context.WithValue(t.Context(), schedulerBudgetValue{}, "captured")
			ctx, cancel := context.WithCancel(values)
			var caller *fixtureDeadline
			if name == "expired" {
				cancel()
				caller = newFixtureDeadline(values, 5*time.Second)
				ctx, cancel = caller, caller.stop
			}
			defer cancel()
			nacks := 0
			h.queue = mcp.NewProtocolEnqueuer(func(child context.Context, method string, p json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerNack {
					nacks++
					if child.Err() != nil || child.Value(schedulerBudgetValue{}) != "captured" {
						t.Errorf("cleanup did not detach cancellation/preserve values: %v", child.Err())
					}
					if _, ok := child.Deadline(); !ok {
						t.Error("unbounded cleanup")
					}
				}
				r, e := h.registry.HandleRequest(child, "detached-selection", "daemon", method, p)
				return r, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			h.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
				if name == "cancelled" {
					cancel()
				}
				if name == "expired" {
					caller.expire()
					t.Logf("config entry expired caller deadline=%s cause=%v", caller.cutoff, context.Cause(caller))
					if caller.Err() != context.DeadlineExceeded {
						t.Error("config callback did not expire its caller")
					}
				}
				return dispatch.ConfigSnapshot{}, errors.New("known preparation refusal")
			}
			if e := h.producer(t).Pass(ctx); e == nil {
				t.Fatal("configuration refusal disappeared")
			}
			if nacks != 1 {
				t.Fatalf("cleanup count=%d", nacks)
			}
			f.assertLifecycle(t, task, "todo", "")
			if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 0 {
				t.Fatalf("cleanup returned before exact retirement: %d %v", n, e)
			}
		})
	}
}

func TestSchedulerProducer_UncertaintyOutranksLaterRefusal(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "unknown delivery followed by refusal")
	h := newSchedulerHostFixture(t, f)
	phase := 0
	corrupt := schedulerCorruptSubmission(t)
	h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		next := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			r, e := h.registry.HandleRequest(ctx, "later-refusal", "daemon", method, raw)
			return r, schedulerResponseEvidence(e)
		}
		if method == hostproto.MethodEnqueue && phase == 0 {
			return nil, errors.New("earlier delivery unknown")
		}
		if phase == 1 {
			return corrupt(ctx, method, raw, next)
		}
		return next(ctx, method, raw)
	}, func() []string { return []string{"engine"} })
	h.deps.Enqueuer = h.queue
	if e := h.producer(t).Pass(t.Context()); e == nil {
		t.Fatal("missing first uncertainty")
	}
	old, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
	if e != nil || len(old) != 1 {
		t.Fatalf("first uncertainty: %+v %v", old, e)
	}
	phase = 1
	if e = h.producer(t).Pass(t.Context()); e == nil {
		t.Fatal("later refusal erased pending recovery")
	}
	held, e := h.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), old[0].Request.ReservationID)
	if e != nil || held.RetiredAt != nil || held.RunID != old[0].RunID || held.ProviderAdmissionKey != old[0].ProviderAdmissionKey {
		t.Fatalf("later refusal erased earlier exposure: %+v %v", held, e)
	}
	var queued int
	if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 0 {
		t.Fatalf("unknown/refused invocation accepted unexpectedly: %d %v", queued, e)
	}
	cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
	if e = cold.producer(t).Pass(t.Context()); e != nil {
		t.Fatal(e)
	}
	if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=? AND run_id=? AND admission_key=?", task, held.RunID, held.ProviderAdmissionKey).Scan(&queued); e != nil || queued != 1 {
		t.Fatalf("recovery abandoned exact candidate: %d %v", queued, e)
	}
}

func TestSchedulerProducer_CleanupUnavailableRetainsCapacity(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		name := "transport"
		if blocked {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			f := newRedispatchFixture(t)
			task := f.createTask(t, "safe cleanup temporarily unavailable")
			h := newSchedulerHostFixture(t, f)
			var timer *fixtureTimer
			pass := t.Context()
			if blocked {
				timer = newFixtureTimer(t, "dispatch-detached-cleanup", 5*time.Second)
				pass = timer.attach(pass, "dispatch-reconcile", "dispatch-preparation")
			}
			finished := false
			h.queue = mcp.NewProtocolEnqueuer(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
				if method == daemonproto.MethodSchedulerNack {
					defer func() { finished = true }()
					if blocked {
						if _, ok := ctx.Deadline(); !ok {
							t.Error("conditional cleanup lost its bound")
							return nil, errors.New("unbounded cleanup")
						}
						err := timer.expire(ctx)
						if err != context.DeadlineExceeded {
							t.Errorf("Nack received %v rather than its own deadline expiry", err)
						}
						return nil, err
					}
					return nil, errors.New("conditional release transport unavailable")
				}
				r, e := h.registry.HandleRequest(ctx, "cleanup-unavailable", "daemon", method, raw)
				return r, schedulerResponseEvidence(e)
			}, func() []string { return []string{"engine"} })
			h.deps.Enqueuer = h.queue
			h.deps.ConfigSource = func() (dispatch.ConfigSnapshot, error) {
				return dispatch.ConfigSnapshot{}, errors.New("preparation configuration refused")
			}
			if e := h.producer(t).Pass(pass); e == nil {
				t.Fatal("unavailable release disappeared")
			}
			if !finished {
				t.Fatal("cleanup returned without joining its provider call")
			}
			slots, e := h.deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), h.root)
			if e != nil || len(slots) != 1 || slots[0].RunID != "" {
				t.Fatalf("failed cleanup freed/changed quota: %+v %v", slots, e)
			}
			f.assertLifecycle(t, task, "claimed", schedulerAgentID)
			cold := newSchedulerHostFixture(t, producerSecondConnection(t, f))
			if e = cold.producer(t).Pass(t.Context()); e != nil {
				t.Fatal(e)
			}
			old, e := h.deps.AdmissionJournal.ReadSchedulerCapacity(t.Context(), slots[0].Request.ReservationID)
			if e != nil || old.RetiredAt == nil {
				t.Fatalf("cold exact cleanup did not settle original: %+v %v", old, e)
			}
			var queued int
			if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", task).Scan(&queued); e != nil || queued != 1 {
				t.Fatalf("capacity did not recover after cleanup restored: %d %v", queued, e)
			}
		})
	}
}

func TestSchedulerProducer_CompensatedRefusalRetirement(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, schedulerCorruptSubmission(t))
	service := dispatch.NewService(deps)
	prepared, e := service.PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	defer prepared.FinalizeSession(t.Context())
	siblingDeps := deps
	siblingDeps.AdmissionJournal = admissionstore.New(filepath.Join(deps.ProjectRoot, "daemon.db"))
	replay, e := dispatch.NewService(siblingDeps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine"}, selected, dispatch.ConfigSnapshot{})
	if e != nil {
		t.Fatal(e)
	}
	defer replay.FinalizeSession(t.Context())
	path := filepath.Join(deps.ProjectRoot, "daemon.db")
	if _, e = os.Stat(path); e != nil {
		t.Fatal(e)
	}
	db, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close admission database: %v", err)
		}
	}()
	if _, e = db.Exec(`CREATE TRIGGER refuse_capacity_retirement BEFORE UPDATE ON dispatch_scheduler_capacity WHEN NEW.retired_at IS NOT NULL BEGIN SELECT RAISE(ABORT,'retirement unavailable'); END`); e != nil {
		t.Fatal(e)
	}
	out, e := prepared.Submit(t.Context())
	if e == nil || out.SubmissionOutcome != dispatch.SubmissionRejected {
		t.Fatalf("missing safe-refusal retirement failure: %+v %v", out, e)
	}
	slots, e := deps.AdmissionJournal.OutstandingSchedulerCapacity(t.Context(), deps.ProjectRoot)
	if e != nil || len(slots) != 1 {
		t.Fatalf("failed retirement not retained: %+v %v", slots, e)
	}
	record, e := deps.AdmissionJournal.SchedulerAdmission(t.Context(), slots[0])
	if e != nil {
		t.Fatal(e)
	}
	state, e := deps.AdmissionJournal.ReadSubmission(t.Context(), record)
	if e != nil || !state.Compensated() {
		t.Fatalf("fault did not follow actual provider compensation: %+v %v", state, e)
	}
	f.assertLifecycle(t, selected.Grant.Item.Key, "todo", "")
	if _, e = db.Exec("DROP TRIGGER refuse_capacity_retirement"); e != nil {
		t.Fatal(e)
	}
	again, e := replay.Submit(t.Context())
	if e == nil || again.SubmissionOutcome != dispatch.SubmissionRejected || again.RunID != out.RunID {
		t.Fatalf("compensated replay changed disposition/identity: %+v %v", again, e)
	}
	if n, e := deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), deps.ProjectRoot); e != nil || n != 0 {
		t.Fatalf("already-compensated replay failed exact retirement: %d %v", n, e)
	}
	var queued int
	if e = f.store.DB().QueryRow("SELECT count(*) FROM task_queue WHERE task_id=?", selected.Grant.Item.Key).Scan(&queued); e != nil || queued != 0 {
		t.Fatalf("rejected replay submitted work: %d %v", queued, e)
	}
	var attempts int
	if e = db.QueryRow("SELECT count(*) FROM dispatch_enqueue_attempts WHERE run_id=?", out.RunID).Scan(&attempts); e != nil || attempts != 1 {
		t.Fatalf("compensated peer granted another enqueue invocation: %d %v", attempts, e)
	}
}
