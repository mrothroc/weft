package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// Frontier-only fakes above intentionally cannot grant authority. All lifecycle
// tests share the actual provider/store and one production receipt writer.
type durableQueueFixture struct {
	p                *SDLCQueueProvider
	s                *pluginsqlite.SQLiteStore
	clock            *queueTestClock
	project, release string
}

func durableQueue(t *testing.T, interval time.Duration, decorate ...func(*pluginsqlite.SQLiteStore) storage.Store) *durableQueueFixture {
	t.Helper()
	root := t.TempDir()
	s, e := pluginsqlite.New(filepath.Join(root, "sdlc.db"), root, false)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = s.Close() })
	project, e := s.CreateProject(t.Context(), model.CreateProject{Name: "scheduler"})
	if e != nil {
		t.Fatal(e)
	}
	release, e := s.CreateRelease(t.Context(), model.CreateRelease{ProjectID: project.ID, Name: "active", Status: "in_progress"})
	if e != nil {
		t.Fatal(e)
	}
	var store storage.Store = s
	for _, wrap := range decorate {
		store = wrap(s)
	}
	ctx, cancel := context.WithCancel(t.Context())
	clock := newQueueTestClock(time.Now().UTC())
	p := NewSDLCQueueProvider(ctx, store, nil, "daemon", time.Minute, interval, WithSchedulerLeaseClock(clock.Now))
	t.Cleanup(func() { cancel(); waitForReaperShutdown(t, p) })
	return &durableQueueFixture{p, s, clock, project.ID, release.ID}
}
func (f *durableQueueFixture) task(t *testing.T, title, priority string) string {
	t.Helper()
	task, e := f.s.CreateTask(t.Context(), model.CreateTask{ProjectID: f.project, ReleaseID: f.release, Title: title, Priority: priority})
	if e != nil {
		t.Fatal(e)
	}
	return task.ID
}
func (f *durableQueueFixture) lease(t *testing.T) daemon.WorkLease {
	t.Helper()
	w, e := f.p.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{f.release}})
	if e != nil {
		t.Fatal(e)
	}
	return w
}
func (f *durableQueueFixture) assertTask(t *testing.T, id string, status model.TaskStatus, owner string) {
	t.Helper()
	task, e := f.s.GetTask(t.Context(), id)
	if e != nil || task.Status != status || task.ClaimedBy != owner {
		t.Fatalf("task lifecycle=%+v err=%v", task, e)
	}
}
func (f *durableQueueFixture) complete(t *testing.T, w daemon.WorkLease) {
	t.Helper()
	summary := "done"
	c := daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: &summary}
	a := hostproto.SchedulerAcquisitionFromLease(w)
	d, e := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if e != nil {
		t.Fatal(e)
	}
	svc := runtimeinit.NewRootTaskService(f.s, f.s.WorkflowProjectRoot(), false)
	from, state := string(model.TaskStatusClaimed), string(model.TaskStatusInProgress)
	entry := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}
	digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ApplySchedulerLifecycle(t.Context(), f.s, daemonproto.SchedulerLifecycleApplyParams{
		Version: 1, Acquisition: a, Command: entry, CommandDigest: digest, EffectID: uuid.NewString(),
	}, f.clock.Now); err != nil {
		t.Fatal(err)
	}
	if _, e = svc.ApplySchedulerLifecycle(t.Context(), f.s, daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, Command: c, CommandDigest: d, EffectID: uuid.NewString()}, f.clock.Now); e != nil {
		t.Fatal(e)
	}
}
func queueFence(err error) bool {
	var pe *transport.ProtocolError
	return errors.As(err, &pe) && pe.ErrorKind() == daemonproto.ErrorKindLifecycleFenced
}
func TestSDLCQueueProviderLeaseHappyPath(t *testing.T) {
	f := durableQueue(t, time.Hour)
	f.task(t, "low", "low")
	id := f.task(t, "critical", "critical")
	w := f.lease(t)
	if w.Item.Key != id || w.Item.Priority != 0 || w.Attempt != 1 || w.Generation != "1" || w.AcquisitionID == "" || w.LeaseToken == "" || strings.Contains(w.LeaseToken, id) {
		t.Fatalf("grant not a complete opaque acquisition: %+v", w.Item)
	}
	if !w.ExpiresAt.Equal(f.clock.Now().Add(time.Minute)) {
		t.Fatal("grant expiry did not use provider clock")
	}
	f.assertTask(t, id, model.TaskStatusClaimed, "daemon")
	var payload map[string]string
	if e := json.Unmarshal(w.Item.Payload, &payload); e != nil || payload["id"] != id || payload["release_id"] != f.release {
		t.Fatal("payload changed", e)
	}
}
func TestSDLCQueueProviderLeaseEmptyWindowUsesOpenReleases(t *testing.T) {
	f := durableQueue(t, time.Hour)
	id := f.task(t, "open", "high")
	w, e := f.p.Lease(t.Context(), daemon.FrontierWindow{})
	if e != nil || w.Item.Key != id {
		t.Fatal("empty-window frontier changed", e)
	}
}
func TestLeasePayloadMarshalFailureDoesNotClaimTask(t *testing.T) {
	f := durableQueue(t, time.Hour)
	id := f.task(t, "marshal", "high")
	injected := errors.New("marshal fault")
	f.p.marshalPayload = func(any) ([]byte, error) { return nil, injected }
	if _, e := f.p.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{f.release}}); !errors.Is(e, injected) {
		t.Fatal(e)
	}
	f.assertTask(t, id, model.TaskStatusTodo, "")
	f.p.marshalPayload = json.Marshal
	if w := f.lease(t); w.Generation != "1" || w.Attempt != 1 {
		t.Fatal("marshal failure consumed acquisition")
	}
}
func TestSDLCQueueProviderLeaseCachesListingAndSkipsClaimConflict(t *testing.T) {
	f := durableQueue(t, time.Hour)
	first := f.task(t, "first", "critical")
	second := f.task(t, "second", "high")
	a := f.lease(t)
	b := f.lease(t)
	if a.Item.Key != first || b.Item.Key != second {
		t.Fatal("current durable head was not skipped")
	}
	f.complete(t, a)
	if e := f.p.Ack(queuecontract.WithAcquisition(t.Context(), a), a.LeaseToken); e != nil {
		t.Fatal(e)
	}
	if _, e := f.p.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{f.release}}); e == nil {
		t.Fatal("cached held work was granted twice")
	}
}
func TestSDLCQueueProviderLeaseClassifiesStoreAndClaimErrors(t *testing.T) {
	p := newTestSDLCQueueProvider(t, &fakeQueueStore{listErr: context.DeadlineExceeded}, nil, "daemon", time.Minute)
	if _, e := p.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{"release"}}); !errors.Is(e, ErrProviderTimeout) {
		t.Fatal(e)
	}
	f := durableQueue(t, time.Hour)
	id := f.task(t, "held", "high")
	a := f.lease(t)
	if _, e := f.p.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{f.release}}); !errors.Is(e, daemon.ErrLeaseConflict) {
		t.Fatal("current acquisition did not conflict", e)
	}
	f.assertTask(t, id, model.TaskStatusClaimed, "daemon")
	if a.Generation != "1" {
		t.Fatal("conflict advanced head")
	}
}
func TestSDLCQueueProviderAck(t *testing.T) {
	f := durableQueue(t, time.Hour)
	f.task(t, "receipt", "high")
	w := f.lease(t)
	ctx := queuecontract.WithAcquisition(t.Context(), w)
	if e := f.p.Ack(ctx, w.LeaseToken); e == nil {
		t.Fatal("Ack manufactured a terminal receipt")
	}
	f.complete(t, w)
	for i := 0; i < 2; i++ {
		if e := f.p.Ack(ctx, w.LeaseToken); e != nil {
			t.Fatal("current historical Ack failed", e)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if e := f.p.Ack(cancelled, w.LeaseToken); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
func TestSDLCQueueProviderAckPrunesAttempts(t *testing.T) {
	f := durableQueue(t, time.Hour)
	id := f.task(t, "attempt", "high")
	a := f.lease(t)
	f.complete(t, a)
	if e := f.p.Ack(queuecontract.WithAcquisition(t.Context(), a), a.LeaseToken); e != nil {
		t.Fatal(e)
	}
	f.p.mu.Lock()
	_, exists := f.p.attempts[id]
	f.p.mu.Unlock()
	if exists {
		t.Fatal("Ack retained volatile attempts")
	}
	var generation int
	if e := f.s.DB().QueryRow("SELECT generation FROM dispatch_lifecycle_handles WHERE task_id=?", id).Scan(&generation); e != nil || generation != 1 {
		t.Fatal("Ack erased durable high-water", e)
	}
}
func TestSDLCQueueProviderFail(t *testing.T) {
	f := durableQueue(t, time.Hour)
	id := f.task(t, "failure", "high")
	w := f.lease(t)
	ctx := queuecontract.WithAcquisition(t.Context(), w)
	if e := f.p.Fail(ctx, w.LeaseToken, "engine failed"); e != nil {
		t.Fatal(e)
	}
	f.assertTask(t, id, model.TaskStatusBlocked, "")
	if e := f.p.Fail(ctx, w.LeaseToken, "different effect"); e == nil {
		t.Fatal("second terminal effect admitted")
	}
}
func TestSDLCQueueProviderExtend(t *testing.T) {
	f := durableQueue(t, time.Hour)
	f.task(t, "renew", "high")
	w := f.lease(t)
	expiry, e := f.p.Extend(t.Context(), w.LeaseToken, time.Second)
	if e != nil || !expiry.Equal(w.ExpiresAt.Add(time.Second)) {
		t.Fatal(expiry, e)
	}
	if _, e = f.p.Extend(t.Context(), w.LeaseToken, -time.Second); e == nil {
		t.Fatal("negative extension admitted")
	}
}
func TestSDLCQueueProviderReaperReleasesExpiredLeases(t *testing.T) {
	f := durableQueue(t, time.Hour)
	first := f.task(t, "expired", "critical")
	f.task(t, "live", "high")
	a := f.lease(t)
	f.clock.Set(f.clock.Now().Add(30 * time.Second))
	b := f.lease(t)
	f.clock.Set(a.ExpiresAt)
	summary, e := f.p.ReapExpiredLeases(t.Context())
	if e != nil || summary.Released != 1 {
		t.Fatal(summary, e)
	}
	f.assertTask(t, first, model.TaskStatusTodo, "")
	f.assertTask(t, b.Item.Key, model.TaskStatusClaimed, "daemon")
	c := f.lease(t)
	if c.Generation != "2" || c.LeaseToken == a.LeaseToken {
		t.Fatal("expiry reset/reused authority")
	}
}
func TestSDLCQueueProviderReaperTickerReleasesExpiredLeases(t *testing.T) {
	f := durableQueue(t, time.Millisecond)
	id := f.task(t, "ticker", "high")
	w := f.lease(t)
	f.clock.Set(w.ExpiresAt)
	deadline := time.After(time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		task, e := f.s.GetTask(t.Context(), id)
		if e != nil {
			t.Fatal(e)
		}
		if task.ClaimedBy == "" {
			return
		}
		select {
		case <-deadline:
			t.Fatal("persisted expiry was not recovered by ticker")
		case <-tick.C:
		}
	}
}
func TestSDLCQueueProvider_ReapRestartAndRetainedHead(t *testing.T) {
	f := durableQueue(t, time.Hour)
	id := f.task(t, "restart", "high")
	a := f.lease(t)
	f.clock.Set(a.ExpiresAt)
	fresh := newTestSDLCQueueProvider(t, f.s, nil, "daemon", time.Minute)
	fresh.clock = f.clock.Now
	// No volatile lease entry is copied to the replacement provider.
	summary, e := fresh.ReapExpiredLeases(t.Context())
	if e != nil || summary.Released != 1 {
		t.Fatal("restart ignored persisted head", summary, e)
	}
	f.assertTask(t, id, model.TaskStatusTodo, "")
}

type queueLifecycleFaultStore struct {
	*pluginsqlite.SQLiteStore
	candidateErr error
	beforeUpdate func(context.Context) error
	releaseErr   error
}

func (s *queueLifecycleFaultStore) SchedulerRecoveryCandidates(ctx context.Context, now time.Time) ([]daemonproto.SchedulerAcquisition, error) {
	if s.candidateErr != nil {
		return nil, s.candidateErr
	}
	return s.SQLiteStore.SchedulerRecoveryCandidates(ctx, now)
}
func (s *queueLifecycleFaultStore) UpdateSchedulerAcquisition(ctx context.Context, a daemonproto.SchedulerAcquisition, op string, by time.Duration, clock func() time.Time, release func(storage.Store) error) (time.Time, error) {
	if s.beforeUpdate != nil {
		if e := s.beforeUpdate(ctx); e != nil {
			return time.Time{}, e
		}
	}
	return s.SQLiteStore.UpdateSchedulerAcquisition(ctx, a, op, by, clock, func(tx storage.Store) error {
		if s.releaseErr != nil {
			return s.releaseErr
		}
		return release(tx)
	})
}
func TestSDLCQueueProvider_ReapReadFailureRetainsLease(t *testing.T) {
	var fault *queueLifecycleFaultStore
	f := durableQueue(t, time.Hour, func(s *pluginsqlite.SQLiteStore) storage.Store {
		fault = &queueLifecycleFaultStore{SQLiteStore: s}
		return fault
	})
	id := f.task(t, "read failure", "high")
	w := f.lease(t)
	f.clock.Set(w.ExpiresAt)
	injected := errors.New("read unavailable")
	fault.candidateErr = injected
	if _, e := f.p.ReapExpiredLeases(t.Context()); !errors.Is(e, injected) {
		t.Fatal(e)
	}
	f.assertTask(t, id, model.TaskStatusClaimed, "daemon")
	if _, e := f.p.Acquisition(w.LeaseToken); e != nil {
		t.Fatal("read uncertainty discarded local routing evidence", e)
	}
}
func TestSDLCQueueProvider_ReapVersionConflict(t *testing.T) {
	var fault *queueLifecycleFaultStore
	f := durableQueue(t, time.Hour, func(s *pluginsqlite.SQLiteStore) storage.Store {
		fault = &queueLifecycleFaultStore{SQLiteStore: s}
		return fault
	})
	id := f.task(t, "conflict", "high")
	w := f.lease(t)
	f.clock.Set(w.ExpiresAt)
	fault.releaseErr = model.ErrConflict
	summary, e := f.p.ReapExpiredLeases(t.Context())
	if !errors.Is(e, model.ErrConflict) || summary.Deferred != 1 {
		t.Fatal("admitted CAS conflict not deferred", summary, e)
	}
	f.assertTask(t, id, model.TaskStatusClaimed, "daemon")
	fault.releaseErr = nil
	summary, e = f.p.ReapExpiredLeases(t.Context())
	if e != nil || summary.Released != 1 {
		t.Fatal(summary, e)
	}
	f.assertTask(t, id, model.TaskStatusTodo, "")
}
func TestSDLCQueueProvider_ReapStateDecisions(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusCancelled, model.TaskStatusBlocked, model.TaskStatusEscalated} {
		t.Run(string(status), func(t *testing.T) {
			f := durableQueue(t, time.Hour)
			id := f.task(t, "recorded outcome", "high")
			w := f.lease(t)
			// A historical recorded outcome must be retired, never reopened. Fixtures
			// deliberately model a provider that crashed before recording settlement.
			if _, e := f.s.DB().Exec(`UPDATE tasks SET status=?,claimed_by='',claimed_at=NULL,completed_at=CASE WHEN ?='completed' THEN updated_at ELSE NULL END WHERE id=?`, status, status, id); e != nil {
				t.Fatal(e)
			}
			f.clock.Set(w.ExpiresAt)
			summary, e := f.p.ReapExpiredLeases(t.Context())
			if e != nil || summary.Retired != 1 {
				t.Fatal(summary, e)
			}
			f.assertTask(t, id, status, "")
		})
	}
}
func TestSDLCQueueProvider_ReapUnresolvedStateRetainsLease(t *testing.T) {
	for _, fault := range []string{"foreign_owner", "unknown_status", "missing_task"} {
		t.Run(fault, func(t *testing.T) {
			f := durableQueue(t, time.Hour)
			id := f.task(t, "uncertain", "high")
			w := f.lease(t)
			switch fault {
			case "foreign_owner":
				if _, e := f.s.DB().Exec(`UPDATE tasks SET claimed_by='successor' WHERE id=?`, id); e != nil {
					t.Fatal(e)
				}
			case "unknown_status":
				if _, e := f.s.DB().Exec(`PRAGMA ignore_check_constraints=ON`); e != nil {
					t.Fatal(e)
				}
				if _, e := f.s.DB().Exec(`UPDATE tasks SET status='future_state' WHERE id=?`, id); e != nil {
					t.Fatal(e)
				}
			case "missing_task":
				if _, e := f.s.DB().Exec(`DROP TRIGGER dispatch_task_delete_guard`); e != nil {
					t.Fatal(e)
				}
				if _, e := f.s.DB().Exec(`DELETE FROM tasks WHERE id=?`, id); e != nil {
					t.Fatal(e)
				}
			}
			f.clock.Set(w.ExpiresAt)
			summary, e := f.p.ReapExpiredLeases(t.Context())
			if e == nil || summary.Deferred != 1 {
				t.Fatal("uncertain state treated as resolved", summary, e)
			}
			if _, e = f.p.Acquisition(w.LeaseToken); e != nil {
				t.Fatal("uncertain acquisition discarded", e)
			}
		})
	}
}
func TestSDLCQueueProvider_ReapDoesNotBlockOtherLeases(t *testing.T) {
	var fault *queueLifecycleFaultStore
	f := durableQueue(t, time.Hour, func(s *pluginsqlite.SQLiteStore) storage.Store {
		fault = &queueLifecycleFaultStore{SQLiteStore: s}
		return fault
	})
	f.task(t, "first", "critical")
	f.task(t, "second", "high")
	a := f.lease(t)
	f.clock.Set(a.ExpiresAt)
	entered, proceed := make(chan struct{}), make(chan struct{})
	fault.beforeUpdate = func(ctx context.Context) error {
		close(entered)
		select {
		case <-proceed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() { _, e := f.p.ReapExpiredLeases(t.Context()); done <- e }()
	<-entered
	// The provider mutex must not be held across admission I/O. A different
	// acquisition can proceed while this candidate waits before the store writer.
	b := f.lease(t)
	if b.Item.Key == a.Item.Key {
		t.Fatal("predecessor was granted twice")
	}
	close(proceed)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
}
func TestSDLCQueueProvider_ReapCancelledWaiterRetainsLease(t *testing.T) {
	var fault *queueLifecycleFaultStore
	f := durableQueue(t, time.Hour, func(s *pluginsqlite.SQLiteStore) storage.Store {
		fault = &queueLifecycleFaultStore{SQLiteStore: s}
		return fault
	})
	id := f.task(t, "cancel waiting", "high")
	a := f.lease(t)
	f.clock.Set(a.ExpiresAt)
	entered := make(chan struct{})
	fault.beforeUpdate = func(ctx context.Context) error { close(entered); <-ctx.Done(); return ctx.Err() }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, e := f.p.ReapExpiredLeases(ctx); done <- e }()
	<-entered
	cancel()
	if e := <-done; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	f.assertTask(t, id, model.TaskStatusClaimed, "daemon")
}
