package runtime

import (
	"context"
	"errors"

	"sync"

	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/escalation"

	"wefthq.dev/weft/internal/daemon/session"
)

// daemonMockScopeProvider implements daemon.ScopeProvider.
type daemonMockScopeProvider struct {
	mu     sync.Mutex
	scopes []string
}

func newDaemonScopeProvider(scopeIDs ...string) *daemonMockScopeProvider {
	return &daemonMockScopeProvider{scopes: append([]string(nil), scopeIDs...)}
}

func (m *daemonMockScopeProvider) CurrentScope() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.scopes...)
}

func (m *daemonMockScopeProvider) Recompute(_ context.Context) error { return nil }

func (m *daemonMockScopeProvider) OnItemComplete(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}

// scopedWorkItem is a work item tied to a specific scope (release ID).
type scopedWorkItem struct {
	taskID  string
	scopeID string
}

// daemonMockQueue implements daemon.Queue. It serves a pre-loaded list of
// task IDs and only returns items whose scope is in the frontier window.
// When window.IDs is empty (no filter), all items are eligible.
type daemonMockQueue struct {
	mu     sync.Mutex
	items  []scopedWorkItem
	leased map[string]string // leaseToken -> taskID
}

func newDaemonQueue(items ...scopedWorkItem) *daemonMockQueue {
	return &daemonMockQueue{
		items:  append([]scopedWorkItem(nil), items...),
		leased: make(map[string]string),
	}
}

func (q *daemonMockQueue) Lease(_ context.Context, window daemon.FrontierWindow) (daemon.WorkLease, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	frontierSet := make(map[string]bool)
	for _, id := range window.IDs {
		frontierSet[id] = true
	}

	for i, item := range q.items {
		// If frontier is non-empty, only serve items in that frontier.
		if len(window.IDs) > 0 && !frontierSet[item.scopeID] {
			continue
		}
		q.items = append(q.items[:i], q.items[i+1:]...)
		token := "lease-" + item.taskID
		q.leased[token] = item.taskID
		return daemon.WorkLease{
			LeaseToken: token,
			Item: daemon.WorkItem{
				Key:  item.taskID,
				Kind: "test.task",
				Metadata: map[string]string{
					"task_id":  item.taskID,
					"scope_id": item.scopeID,
				},
			},
			ExpiresAt: time.Now().Add(time.Minute),
			Attempt:   1,
		}, nil
	}
	return daemon.WorkLease{}, daemon.ErrNoWork
}

func (q *daemonMockQueue) Ack(_ context.Context, _ string) error { return nil }

func (q *daemonMockQueue) Fail(_ context.Context, _, _ string) error { return nil }

func (q *daemonMockQueue) Nack(_ context.Context, _, _ string) error { return nil }

func (q *daemonMockQueue) Extend(_ context.Context, _ string, _ time.Duration) (time.Time, error) {
	return time.Now().Add(time.Minute), nil
}

// daemonMockClaimer implements scheduler.TaskClaimer.
type daemonMockClaimer struct {
	mu       sync.Mutex
	claimed  map[string]string
	released []string
}

func newDaemonClaimer() *daemonMockClaimer {
	return &daemonMockClaimer{
		claimed: make(map[string]string),
	}
}

func (m *daemonMockClaimer) Claim(_ context.Context, taskID, agentID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.claimed[taskID] = agentID
	return nil
}

func (m *daemonMockClaimer) Release(_ context.Context, taskID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.claimed, taskID)
	m.released = append(m.released, taskID)
	return nil
}

func (m *daemonMockClaimer) MarkFailed(_ context.Context, taskID, reason string) error {
	return nil
}

func (m *daemonMockClaimer) getReleasedTasks() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.released))
	copy(out, m.released)
	return out
}

// TestDaemonE2E_EscalationStore verifies that escalation records are persisted
// to the SQLite-backed escalation store and can be resolved.
func TestDaemonE2E_EscalationStore(t *testing.T) {
	t.Parallel()

	dbPath := "file:" + t.TempDir() + "/escalation.db"
	store, err := escalation.NewStore(dbPath)
	if err != nil {
		t.Fatalf("failed to create escalation store: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close escalation store: %v", err)
		}
	})

	ctx := context.Background()

	// Create an escalation.
	esc, err := store.CreateEscalation(ctx, &escalation.Escalation{
		TaskID:       "esc-store-task",
		Question:     "Which database to use?",
		Options:      []string{"PostgreSQL", "SQLite"},
		ExecutorName: "test-executor",
	})
	if err != nil {
		t.Fatalf("failed to create escalation: %v", err)
	}

	// Verify it appears in pending list.
	pending, err := store.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("failed to list pending: %v", err)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending escalation, got %d", len(pending))
	}
	if pending[0].TaskID != "esc-store-task" {
		t.Errorf("expected task ID esc-store-task, got %s", pending[0].TaskID)
	}

	// Resolve the escalation.
	resolved, err := store.ResolveEscalation(ctx, esc.ID, "Use SQLite", "operator")
	if err != nil {
		t.Fatalf("failed to resolve escalation: %v", err)
	}
	if resolved.Answer != "Use SQLite" {
		t.Errorf("expected answer 'Use SQLite', got %q", resolved.Answer)
	}
	if resolved.ResolvedAt == nil {
		t.Error("expected ResolvedAt to be set")
	}

	// Verify no more pending.
	pending, err = store.ListPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("failed to list pending after resolve: %v", err)
	}
	if len(pending) != 0 {
		t.Errorf("expected 0 pending after resolve, got %d", len(pending))
	}
}

// TestDaemonE2E_SessionTimeoutDetection verifies that sessions that exceed
// the timeout are detected and the task claim is released.
func TestDaemonE2E_SessionTimeoutDetection(t *testing.T) {
	t.Parallel()

	tracker := session.NewTracker()
	claimer := newDaemonClaimer()

	// Use a very short timeout so we can test detection quickly.
	timeout := 50 * time.Millisecond
	scanInterval := 20 * time.Millisecond

	detector := session.NewTimeoutDetector(
		tracker,
		timeout,
		scanInterval,
		func(ctx context.Context, taskID string) error {
			return claimer.Release(ctx, taskID)
		},
	)

	// Start a session, then let it go stale.
	tracker.StartSession("stale-task", "test-executor")
	if err := claimer.Claim(context.Background(), "stale-task", "daemon"); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go detector.Run(ctx)

	// Wait for the session to timeout, synchronising on the tracker's own state
	// rather than on a callback signal. The detector calls onTimeout BEFORE
	// tracker.EndSession, so a signal stored inside the callback fires while the
	// removal below is still pending and the assertions can observe the tracker
	// mid-update -- the race that made this test non-deterministic in CI.
	// Because the detector removes the session only after onTimeout RETURNS, and
	// claimer.Release is synchronous, observing the session absent also
	// guarantees the release has completed: one sync point covers both assertions.
	deadline := time.After(1 * time.Second)
	for tracker.GetSession("stale-task") != nil {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for session timeout detection")
		case <-time.After(10 * time.Millisecond):
		}
	}

	// Verify the session was removed from the tracker.
	if sess := tracker.GetSession("stale-task"); sess != nil {
		t.Error("expected stale session to be removed from tracker")
	}

	// Verify the claim was released.
	released := claimer.getReleasedTasks()
	found := false
	for _, id := range released {
		if id == "stale-task" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected stale-task claim to be released")
	}

	cancel()
}

// The native Service→worker frontier/routing integration is carried by
// TestSchedulerProducer_FrontierAndRouting. This independent queue control keeps
// exact release exclusion and proves excluded work remains available.
func TestDaemonE2E_SchedulerIntegration(t *testing.T) {
	scope := newDaemonScopeProvider("rel-2")
	queue := newDaemonQueue(scopedWorkItem{"task-a", "rel-2"}, scopedWorkItem{"task-b", "rel-2"}, scopedWorkItem{"task-blocked", "rel-3"})
	for _, want := range []string{"task-a", "task-b"} {
		lease, err := queue.Lease(t.Context(), daemon.FrontierWindow{IDs: scope.CurrentScope()})
		if err != nil || lease.Item.Key != want {
			t.Fatalf("frontier selected %+v want %s: %v", lease, want, err)
		}
	}
	if _, err := queue.Lease(t.Context(), daemon.FrontierWindow{IDs: scope.CurrentScope()}); !errors.Is(err, daemon.ErrNoWork) {
		t.Fatalf("blocked scope leaked: %v", err)
	}
	lease, err := queue.Lease(t.Context(), daemon.FrontierWindow{IDs: []string{"rel-3"}})
	if err != nil || lease.Item.Key != "task-blocked" {
		t.Fatalf("excluded item was consumed: %+v %v", lease, err)
	}
}

// TestSchedulerProducer_DaemonLifecycle carries the producer lifecycle through
// actual Service admissions; keep this neutral health projection independent.
func TestDaemonE2E_HealthTransitions(t *testing.T) {
	h := daemon.NewHealth()
	if h.Status().State != daemon.StateStarting {
		t.Fatal("health did not start")
	}
	for _, state := range []daemon.State{daemon.StateRunning, daemon.StateStopping, daemon.StateStopped} {
		h.SetState(state)
		if h.Status().State != state {
			t.Fatalf("health lost state %s", state)
		}
	}
}
