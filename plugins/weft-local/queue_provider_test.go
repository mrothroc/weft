package weftlocal

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon"
	daemonscheduler "wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

func TestListWorkForScopes(t *testing.T) {
	store := &fakeQueueStore{
		tasksByRelease: map[string][]model.Task{
			"rel-a": {
				{ID: "task-a", ReleaseID: "rel-a", Status: model.TaskStatusTodo, Priority: "high"},
			},
			"rel-b": {
				{ID: "task-b", ReleaseID: "rel-b", Status: model.TaskStatusReadyForImplementation, Priority: "critical"},
			},
		},
		depsByTask: map[string][]model.TaskDependency{
			"task-b": {
				{TaskID: "task-b", DependsOnTaskID: "task-a"},
			},
		},
	}

	tasks, deps, err := ListWorkForScopes(context.Background(), store, []string{"rel-a", "rel-b"})
	if err != nil {
		t.Fatalf("ListWorkForScopes() error = %v", err)
	}
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
	if tasks[0].ID != "task-a" || tasks[1].ID != "task-b" {
		t.Fatalf("tasks = %+v, want task-a then task-b", tasks)
	}
	if len(deps) != 1 || deps[0].ItemID != "task-b" || deps[0].DependsOnItemID != "task-a" {
		t.Fatalf("deps = %+v, want task-b -> task-a", deps)
	}
}

// TestListWorkForScopesBatchesReleaseListing pins the O(1) round-trip
// guarantee: a 10-release frontier must reach storage with exactly ONE task
// listing call (the batched ListTasksForReleases), not one ListTasks per
// release. listTasksCalls counts batched-listing invocations.
func TestListWorkForScopesBatchesReleaseListing(t *testing.T) {
	tasksByRelease := make(map[string][]model.Task, 10)
	scopeIDs := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		rel := "rel-" + string(rune('a'+i))
		scopeIDs = append(scopeIDs, rel)
		tasksByRelease[rel] = []model.Task{
			{ID: "task-" + rel, ReleaseID: rel, Status: model.TaskStatusTodo, Priority: "high"},
		}
	}
	store := &fakeQueueStore{tasksByRelease: tasksByRelease}

	tasks, _, err := ListWorkForScopes(context.Background(), store, scopeIDs)
	if err != nil {
		t.Fatalf("ListWorkForScopes() error = %v", err)
	}
	if len(tasks) != 10 {
		t.Fatalf("len(tasks) = %d, want 10", len(tasks))
	}
	if store.listTasksCalls != 1 {
		t.Fatalf("batched task-listing calls = %d, want 1 (10-release frontier must collapse to a single round-trip)", store.listTasksCalls)
	}
}

// BenchmarkListWorkForScopes_TenReleaseFrontier records the storage round-trip
// count for a 10-release frontier so a future regression that reintroduces the
// per-release fan-out shows up as a jump in listTasksCalls.
func BenchmarkListWorkForScopes_TenReleaseFrontier(b *testing.B) {
	tasksByRelease := make(map[string][]model.Task, 10)
	scopeIDs := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		rel := "rel-" + string(rune('a'+i))
		scopeIDs = append(scopeIDs, rel)
		tasksByRelease[rel] = []model.Task{
			{ID: "task-" + rel, ReleaseID: rel, Status: model.TaskStatusTodo, Priority: "high"},
		}
	}

	b.ReportAllocs()
	for n := 0; n < b.N; n++ {
		store := &fakeQueueStore{tasksByRelease: tasksByRelease}
		if _, _, err := ListWorkForScopes(context.Background(), store, scopeIDs); err != nil {
			b.Fatalf("ListWorkForScopes() error = %v", err)
		}
		if store.listTasksCalls != 1 {
			b.Fatalf("task-listing round-trips = %d, want 1", store.listTasksCalls)
		}
	}
}

func TestListWorkForScopesBatchesDependencyLookup(t *testing.T) {
	store := &fakeQueueStore{
		tasksByRelease: map[string][]model.Task{
			"rel-a": {
				{ID: "task-a1", ReleaseID: "rel-a", Status: model.TaskStatusTodo, Priority: "high"},
				{ID: "task-a2", ReleaseID: "rel-a", Status: model.TaskStatusCompleted, Priority: "medium"},
				{ID: "task-a3", ReleaseID: "rel-a", Status: model.TaskStatusReadyForImplementation, Priority: "low"},
			},
			"rel-b": {
				{ID: "task-b1", ReleaseID: "rel-b", Status: model.TaskStatusTodo, Priority: "critical"},
				{ID: "task-b2", ReleaseID: "rel-b", Status: model.TaskStatusCancelled, Priority: "medium"},
				{ID: "task-b3", ReleaseID: "rel-b", Status: model.TaskStatusTodo, Priority: "low"},
			},
		},
		depsByTask: map[string][]model.TaskDependency{
			"task-a2": {
				{TaskID: "task-a2", DependsOnTaskID: "task-a1"},
			},
			"task-b1": {
				{TaskID: "task-b1", DependsOnTaskID: "task-a3"},
			},
			"task-b3": {
				{TaskID: "task-b3", DependsOnTaskID: "task-b2"},
			},
			"outside-task": {
				{TaskID: "outside-task", DependsOnTaskID: "task-a1"},
			},
		},
	}

	tasks, deps, err := ListWorkForScopes(context.Background(), store, []string{"rel-a", "rel-b"})
	if err != nil {
		t.Fatalf("ListWorkForScopes() error = %v", err)
	}
	if len(tasks) != 6 {
		t.Fatalf("len(tasks) = %d, want 6", len(tasks))
	}
	if store.listTaskDepsCalls != 1 {
		t.Fatalf("ListTaskDependencies calls = %d, want 1", store.listTaskDepsCalls)
	}

	wantDeps := map[string]bool{
		"task-a2->task-a1": true,
		"task-b1->task-a3": true,
		"task-b3->task-b2": true,
	}
	if got := workDepSet(deps); !equalStringBoolMaps(got, wantDeps) {
		t.Fatalf("deps = %#v, want %#v", got, wantDeps)
	}
}

func TestListWorkForScopesSkipsDependencyLookupWhenNoTasks(t *testing.T) {
	store := &fakeQueueStore{
		tasksByRelease: map[string][]model.Task{
			"rel-empty": {},
		},
		depsByTask: map[string][]model.TaskDependency{
			"outside-task": {
				{TaskID: "outside-task", DependsOnTaskID: "other-task"},
			},
		},
	}

	tasks, deps, err := ListWorkForScopes(context.Background(), store, []string{"rel-empty"})
	if err != nil {
		t.Fatalf("ListWorkForScopes() error = %v", err)
	}
	if len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want none", tasks)
	}
	if len(deps) != 0 {
		t.Fatalf("deps = %+v, want none", deps)
	}
	if store.listTaskDepsCalls != 0 {
		t.Fatalf("ListTaskDependencies calls = %d, want 0", store.listTaskDepsCalls)
	}
}

func TestListAllOpenWork(t *testing.T) {
	store := &fakeQueueStore{
		releases: []model.Release{
			{ID: "rel-open", Status: "planned"},
			{ID: "rel-active", Status: "in_progress"},
			{ID: "rel-done", Status: "deployed"},
			{ID: "rel-cancelled", Status: "cancelled"},
		},
		tasksByRelease: map[string][]model.Task{
			"rel-open": {
				{ID: "task-open", ReleaseID: "rel-open", Status: model.TaskStatusTodo, Priority: "high"},
			},
			"rel-active": {
				{ID: "task-active", ReleaseID: "rel-active", Status: model.TaskStatusTodo, Priority: "medium"},
			},
			"rel-done": {
				{ID: "task-done", ReleaseID: "rel-done", Status: model.TaskStatusTodo, Priority: "critical"},
			},
		},
	}

	tasks, deps, err := ListAllOpenWork(context.Background(), store)
	if err != nil {
		t.Fatalf("ListAllOpenWork() error = %v", err)
	}
	if len(deps) != 0 {
		t.Fatalf("deps = %+v, want none", deps)
	}
	if len(tasks) != 2 {
		t.Fatalf("len(tasks) = %d, want 2", len(tasks))
	}
	if tasks[0].ID != "task-open" || tasks[1].ID != "task-active" {
		t.Fatalf("tasks = %+v, want open release tasks only", tasks)
	}
}

func TestSDLCQueueProviderLeaseNoWork(t *testing.T) {
	provider := newTestSDLCQueueProvider(t, &fakeQueueStore{}, &fakeQueueClaimer{}, "daemon", time.Minute)

	if _, err := provider.Lease(context.Background(), daemon.FrontierWindow{}); !errors.Is(err, daemon.ErrNoWork) {
		t.Fatalf("Lease(empty frontier) error = %v, want ErrNoWork", err)
	}

	store := &fakeQueueStore{
		tasksByRelease: map[string][]model.Task{
			"rel-1": {
				{ID: "claimed", ReleaseID: "rel-1", Status: model.TaskStatusTodo, Priority: "high", ClaimedBy: "agent"},
			},
		},
	}
	provider = newTestSDLCQueueProvider(t, store, &fakeQueueClaimer{}, "daemon", time.Minute)
	if _, err := provider.Lease(context.Background(), daemon.FrontierWindow{IDs: []string{"rel-1"}}); !errors.Is(err, daemon.ErrNoWork) {
		t.Fatalf("Lease(no eligible work) error = %v, want ErrNoWork", err)
	}
}

func TestSDLCQueueProviderReaperCleanShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	provider := NewSDLCQueueProvider(ctx, &fakeQueueStore{}, &fakeQueueClaimer{}, "daemon", time.Minute, time.Millisecond)

	cancel()
	waitForReaperShutdown(t, provider)
}

func newTestSDLCQueueProvider(t *testing.T, store queueFrontierStore, claimer Claimer, agentID string, leaseTTL time.Duration) *SDLCQueueProvider {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	provider := NewSDLCQueueProvider(ctx, store, claimer, agentID, leaseTTL, time.Hour)
	t.Cleanup(func() {
		waitForReaperShutdown(t, provider)
	})
	return provider
}

func waitForReaperShutdown(t *testing.T, provider *SDLCQueueProvider) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		provider.reaperWG.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reaper goroutine did not shut down")
	}
}

type fakeQueueStore struct {
	tasksByRelease    map[string][]model.Task
	depsByTask        map[string][]model.TaskDependency
	releases          []model.Release
	listErr           error
	depErr            error
	listTasksCalls    int
	listReleasesCalls int
	listTaskDepsCalls int
}

// ListTasksForReleases mirrors the batched storage API the queue frontier now
// consumes: one call returns the tasks for every requested release. The
// listTasksCalls counter therefore increments once per frontier build (not once
// per release), which the cache-invalidation test relies on.
func (s *fakeQueueStore) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.listErr != nil {
		return nil, s.listErr
	}
	s.listTasksCalls++
	out := make([]model.Task, 0)
	for _, id := range releaseIDs {
		out = append(out, s.tasksByRelease[id]...)
	}
	return out, nil
}

func (s *fakeQueueStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.listReleasesCalls++
	statusSet := make(map[string]struct{}, len(filter.Statuses))
	for _, status := range filter.Statuses {
		statusSet[status] = struct{}{}
	}

	out := make([]model.Release, 0, len(s.releases))
	for _, release := range s.releases {
		if len(statusSet) > 0 {
			if _, ok := statusSet[release.Status]; !ok {
				continue
			}
		}
		if filter.Status != "" && release.Status != filter.Status {
			continue
		}
		out = append(out, release)
	}
	return out, nil
}

func (s *fakeQueueStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.depErr != nil {
		return nil, s.depErr
	}
	s.listTaskDepsCalls++
	if filter.TaskIDs != nil {
		if len(filter.TaskIDs) == 0 {
			return []model.TaskDependency{}, nil
		}
		out := make([]model.TaskDependency, 0)
		for _, taskID := range filter.TaskIDs {
			if filter.TaskID != "" && filter.TaskID != taskID {
				continue
			}
			out = append(out, s.depsByTask[taskID]...)
		}
		return out, nil
	}
	out := append([]model.TaskDependency(nil), s.depsByTask[filter.TaskID]...)
	return out, nil
}

func workDepSet(deps []daemonscheduler.WorkDep) map[string]bool {
	out := make(map[string]bool, len(deps))
	for _, dep := range deps {
		out[dep.ItemID+"->"+dep.DependsOnItemID] = true
	}
	return out
}

func equalStringBoolMaps(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		if b[k] != av {
			return false
		}
	}
	return true
}

type queueTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newQueueTestClock(now time.Time) *queueTestClock {
	return &queueTestClock{now: now}
}

func (c *queueTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *queueTestClock) Set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

type fakeQueueClaimer struct{}

func (*fakeQueueClaimer) Claim(context.Context, string, string) error      { return nil }
func (*fakeQueueClaimer) Release(context.Context, string) error            { return nil }
func (*fakeQueueClaimer) MarkFailed(context.Context, string, string) error { return nil }

func TestSchedulerReconciliation_SharedRule(t *testing.T) {
	for _, tc := range []struct {
		state                   model.TaskStatus
		owner                   string
		retry, release, wantErr bool
	}{
		{model.TaskStatusClaimed, "daemon", true, true, false},
		{model.TaskStatusInProgress, "daemon", true, true, false},
		{model.TaskStatusClaimed, "worker", false, false, true},
		{model.TaskStatusInProgress, "daemon:redispatch", false, false, true},
		{model.TaskStatusCompleted, "daemon", false, false, false},
		{model.TaskStatusCancelled, "daemon", false, false, false},
		{model.TaskStatusBlocked, "daemon", false, false, false},
		{model.TaskStatusTodo, "", true, false, false},
		{model.TaskStatusTodo, "daemon", false, false, true},
	} {
		t.Run(string(tc.state)+"/"+tc.owner, func(t *testing.T) {
			got, err := ClassifySchedulerTask(&model.Task{Status: tc.state, ClaimedBy: tc.owner}, "daemon")
			if (err != nil) != tc.wantErr || got.Retry != tc.retry || got.Release != tc.release {
				t.Fatalf("recorded state decision = %+v %v", got, err)
			}
		})
	}
}
