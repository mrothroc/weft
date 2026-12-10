package poolstore

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

func testRegistration(root, worker string, capacity int) Registration {
	return Registration{
		WorkerSession: WorkerSession{ProjectRoot: root, WorkerID: worker, SessionInstance: "session/" + worker},
		Target:        "local", Engines: []string{"engine", "other"}, Capacity: capacity,
	}
}

func registerPoolWorker(t *testing.T, s *Store, reg Registration) {
	t.Helper()
	if err := s.Register(t.Context(), reg); err != nil {
		t.Fatalf("register worker: %v", err)
	}
}

func offerRequest(reg Registration, key string) AcquireNextRequest {
	return AcquireNextRequest{WorkerSession: reg.WorkerSession, OperationKey: key, TTL: time.Minute}
}

func enqueueRouted(t *testing.T, s *Store, id, target, engine string, priority int) Run {
	t.Helper()
	req := enqueueInput(id)
	req.RequiredEngine, req.Target, req.Priority = engine, target, priority
	run, err := s.BeginAdmission(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run, err = s.PublishAdmission(t.Context(), run.AdmissionRef())
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestWorkerRegistrationIsImmutable(t *testing.T) {
	root := projectRoot(t)
	now := testTime
	first := openPool(t, root, func() time.Time { return now })
	second := openPool(t, root, func() time.Time { return now })
	reg := testRegistration(root, "worker", 2)
	registerPoolWorker(t, first, reg)
	retry := reg
	retry.Engines = []string{"other", "engine"}
	registerPoolWorker(t, second, retry)
	for name, change := range map[string]func(*Registration){
		"capacity": func(r *Registration) { r.Capacity++ },
		"engine":   func(r *Registration) { r.Engines = []string{"engine"} },
		"target":   func(r *Registration) { r.Target = "fleet" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := reg
			change(&changed)
			if err := second.Register(t.Context(), changed); !errors.Is(err, ErrConflict) {
				t.Fatalf("changed registration = %v, want conflict", err)
			}
		})
	}
	wrong := reg.WorkerSession
	wrong.ProjectRoot += "/wrong"
	if _, err := first.Pulse(t.Context(), wrong); !errors.Is(err, ErrInvalid) {
		t.Fatalf("wrong-root pulse = %v", err)
	}
	now = now.Add(time.Second)
	at, err := second.Pulse(t.Context(), reg.WorkerSession)
	if err != nil || !at.Equal(now) {
		t.Fatalf("pulse = %v, %v", at, err)
	}
	var seen string
	err = first.db.QueryRowContext(t.Context(), "SELECT last_seen FROM pool_workers WHERE worker_id=?", reg.WorkerID).Scan(&seen)
	if err != nil || seen != timefmt.Format(now) {
		t.Fatalf("durable liveness = %q, %v", seen, err)
	}
	for _, s := range []*Store{first, second} {
		if err := s.CloseSession(t.Context(), reg.WorkerSession); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := second.Pulse(t.Context(), reg.WorkerSession); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed pulse = %v", err)
	}
	if err := first.Register(t.Context(), reg); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("closed registration reopened: %v", err)
	}
	reg.SessionInstance = "replacement"
	registerPoolWorker(t, first, reg)
}

func TestAcquireNextContendsByRoutingPriorityAndCapacity(t *testing.T) {
	root := projectRoot(t)
	now := func() time.Time { return testTime }
	first, second := openPool(t, root, now), openPool(t, root, now)
	reg := testRegistration(root, "worker", 1)
	registerPoolWorker(t, first, reg)
	enqueueRouted(t, first, "wrong-target", "fleet", "engine", 100)
	enqueueRouted(t, first, "wrong-engine", "local", "missing", 100)
	enqueueRouted(t, first, "low", "local", "engine", 1)
	high := enqueueRouted(t, first, "high", "local", "other", 5)
	type result struct {
		Offer
		req AcquireNextRequest
		err error
	}
	out := make(chan result, 2)
	start := make(chan struct{})
	for s, key := range map[*Store]string{first: "a", second: "b"} {
		go func() {
			req := offerRequest(reg, key)
			<-start
			offer, err := s.AcquireNext(t.Context(), req)
			out <- result{offer, req, err}
		}()
	}
	close(start)
	a, b := <-out, <-out
	if b.err == nil {
		a, b = b, a
	}
	if a.err != nil || a.Run.RunID != high.RunID || !errors.Is(b.err, ErrUnavailable) {
		t.Fatalf("want one high-priority winner and one capacity refusal: %q %v / %q %v", a.Run.RunID, a.err, b.Run.RunID, b.err)
	}
	replay, err := second.AcquireNext(t.Context(), a.req)
	if err != nil || replay.Grant != a.Grant || replay.ExecutionID != a.ExecutionID || replay.ExecutionID == "" {
		t.Fatalf("offer replay changed acquisition: %v", err)
	}
	a.req.TTL++
	if _, err := first.AcquireNext(t.Context(), a.req); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed offer retry = %v", err)
	}
	reg = testRegistration(root, "second-worker", 1)
	registerPoolWorker(t, second, reg)
	if got, err := second.AcquireNext(t.Context(), offerRequest(reg, "low")); err != nil || got.Run.RunID != "low" {
		t.Fatalf("second worker got %q, %v", got.Run.RunID, err)
	}
}
