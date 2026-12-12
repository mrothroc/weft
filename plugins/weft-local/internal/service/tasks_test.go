package service

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

func newPluginTestTaskService(t *testing.T) (*TaskService, *pluginsqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := pluginsqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return NewTaskService(DepsFromFullStore(store)), store
}

func createProjectForPluginTasks(t *testing.T, store *pluginsqlite.SQLiteStore) string {
	t.Helper()
	p, err := store.CreateProject(context.Background(), model.CreateProject{Name: "Task Test Project"})
	if err != nil {
		t.Fatalf("creating test project: %v", err)
	}
	return p.ID
}

type reclaimRaceStore struct {
	*pluginsqlite.SQLiteStore
	injected bool
}

type testTaskLifecycleUpdate struct {
	status            *model.TaskStatus
	claimedBy         *string
	claimedAt         **time.Time
	completedAt       **time.Time
	assignedTo        *string
	expectedUpdatedAt *time.Time
}

func (u testTaskLifecycleUpdate) Status() *model.TaskStatus     { return u.status }
func (u testTaskLifecycleUpdate) ClaimedBy() *string            { return u.claimedBy }
func (u testTaskLifecycleUpdate) ClaimedAt() **time.Time        { return u.claimedAt }
func (u testTaskLifecycleUpdate) CompletedAt() **time.Time      { return u.completedAt }
func (u testTaskLifecycleUpdate) AssignedTo() *string           { return u.assignedTo }
func (u testTaskLifecycleUpdate) ExpectedUpdatedAt() *time.Time { return u.expectedUpdatedAt }

func updateTaskLifecycleForServiceTest(t *testing.T, ctx context.Context, store *pluginsqlite.SQLiteStore, taskID string, p testTaskLifecycleUpdate) *model.Task {
	t.Helper()
	if p.expectedUpdatedAt == nil {
		current, err := store.GetTask(ctx, taskID)
		if err != nil {
			t.Fatalf("GetTask before lifecycle update: %v", err)
		}
		p.expectedUpdatedAt = &current.UpdatedAt
	}
	updated, err := store.UpdateTaskLifecycle(ctx, taskID, p)
	if err != nil {
		t.Fatalf("UpdateTaskLifecycle: %v", err)
	}
	return updated
}

type nonBulkTaskLifecycleStore struct {
	storage.TaskLifecycleStore
}

func (s *reclaimRaceStore) injectTaskRace(ctx context.Context, tasks []model.Task) ([]model.Task, error) {
	if s.injected || len(tasks) == 0 {
		return tasks, nil
	}

	s.injected = true
	inProgress := model.TaskStatusInProgress
	current, err := s.GetTask(ctx, tasks[0].ID)
	if err != nil {
		return nil, err
	}
	if _, err := s.UpdateTaskLifecycle(ctx, tasks[0].ID, testTaskLifecycleUpdate{
		status:            &inProgress,
		expectedUpdatedAt: &current.UpdatedAt,
	}); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (s *reclaimRaceStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	tasks, err := s.SQLiteStore.ListTasks(ctx, filter)
	if err != nil {
		return nil, err
	}
	if filter.Status != model.TaskStatusClaimed {
		return tasks, nil
	}
	return s.injectTaskRace(ctx, tasks)
}

func (s *reclaimRaceStore) ListReclaimableClaimedTasks(ctx context.Context, cutoff time.Time) ([]model.Task, error) {
	tasks, err := s.SQLiteStore.ListReclaimableClaimedTasks(ctx, cutoff)
	if err != nil {
		return nil, err
	}
	return s.injectTaskRace(ctx, tasks)
}

type failSecondPluginCompleteUpdateStore struct {
	*pluginsqlite.SQLiteStore
	updateCalls int
}

func (s *failSecondPluginCompleteUpdateStore) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	s.updateCalls++
	if s.updateCalls == 2 {
		return nil, errors.New("injected second update failure")
	}
	return s.SQLiteStore.UpdateTask(ctx, id, p)
}

type noProgressLookupTimedOutStore struct {
	*pluginsqlite.SQLiteStore
}

func (s *noProgressLookupTimedOutStore) ListTaskProgress(ctx context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	return nil, errors.New("ListTaskProgress should not be called when optimized reclaim query is available")
}

type failStatusTransitionStore struct {
	*pluginsqlite.SQLiteStore
}

func (s *failStatusTransitionStore) CreateStatusTransition(context.Context, model.CreateStatusTransition) (*model.StatusTransition, error) {
	return nil, errors.New("injected status transition audit failure")
}

// fallbackReclaimStore embeds the storage.Store INTERFACE (not the concrete
// SQLiteStore) so ListReclaimableClaimedTasks is NOT promoted — that forces
// ReclaimTimedOutTasksWithReport down the non-TimedOutClaimStore fallback path
// where the per-task progress lookup runs. It records the TaskProgressFilter so
// the test can assert the lookup is scoped (LoggedAfter + Limit) rather than
// fetching full history (CL5 R4 item 8).
type fallbackReclaimStore struct {
	storage.Store
	progressFilters []storage.TaskProgressFilter
	progressByTask  map[string][]model.TaskProgress
}

func (s *fallbackReclaimStore) ListTaskProgress(_ context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	s.progressFilters = append(s.progressFilters, filter)
	entries := s.progressByTask[filter.TaskID]
	// Honor the same logged_after + limit semantics the SQLite query applies,
	// so the fallback's "any progress after cutoff?" check is exercised
	// faithfully against the scoped filter.
	var out []model.TaskProgress
	for _, e := range entries {
		if !filter.LoggedAfter.IsZero() && !e.LoggedAt.After(filter.LoggedAfter) {
			continue
		}
		out = append(out, e)
		if filter.Limit > 0 && len(out) >= filter.Limit {
			break
		}
	}
	return out, nil
}

func TestReclaimTimedOutTasks_SkipsTasksModifiedSinceListing(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "Race condition task",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	if _, err := baseSvc.Claim(ctx, task.ID, "agent-a"); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	past := time.Now().Add(-35 * time.Minute)
	pastPtr := &past
	updateTaskLifecycleForServiceTest(t, ctx, store, task.ID, testTaskLifecycleUpdate{claimedAt: &pastPtr})

	svc := NewTaskService(DepsFromFullStore(&reclaimRaceStore{SQLiteStore: store}))
	reclaimed, err := svc.ReclaimTimedOutTasks(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("ReclaimTimedOutTasks: %v", err)
	}
	if reclaimed != 0 {
		t.Fatalf("expected 0 reclaimed tasks, got %d", reclaimed)
	}

	reread, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if reread.Status != model.TaskStatusInProgress {
		t.Fatalf("Status = %q, want %q", reread.Status, model.TaskStatusInProgress)
	}
	if reread.ClaimedBy != "agent-a" {
		t.Fatalf("ClaimedBy = %q, want %q", reread.ClaimedBy, "agent-a")
	}
}

func TestReclaimTimedOutTasks_UsesSingleQueryAndSkipsRecentProgress(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	stale, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "stale claim",
	})
	if err != nil {
		t.Fatalf("Create stale: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, stale.ID, "agent-a"); err != nil {
		t.Fatalf("Claim stale: %v", err)
	}

	recentProgress, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "recent progress claim",
	})
	if err != nil {
		t.Fatalf("Create recent progress: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, recentProgress.ID, "agent-b"); err != nil {
		t.Fatalf("Claim recent progress: %v", err)
	}

	staleInProgress, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "stale in-progress claim",
	})
	if err != nil {
		t.Fatalf("Create stale in-progress: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, staleInProgress.ID, "agent-d"); err != nil {
		t.Fatalf("Claim stale in-progress: %v", err)
	}

	fresh, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "fresh claim",
	})
	if err != nil {
		t.Fatalf("Create fresh: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, fresh.ID, "agent-c"); err != nil {
		t.Fatalf("Claim fresh: %v", err)
	}

	oldClaim := time.Now().Add(-35 * time.Minute)
	oldClaimPtr := &oldClaim
	for _, taskID := range []string{stale.ID, recentProgress.ID} {
		updateTaskLifecycleForServiceTest(t, ctx, store, taskID, testTaskLifecycleUpdate{claimedAt: &oldClaimPtr})
	}
	inProgress := model.TaskStatusInProgress
	updateTaskLifecycleForServiceTest(t, ctx, store, staleInProgress.ID, testTaskLifecycleUpdate{
		status:    &inProgress,
		claimedAt: &oldClaimPtr,
	})

	if _, err := store.CreateTaskProgress(ctx, model.CreateTaskProgress{
		TaskID:     recentProgress.ID,
		Percentage: 50,
		Notes:      "still active",
	}); err != nil {
		t.Fatalf("CreateTaskProgress: %v", err)
	}

	svc := NewTaskService(DepsFromFullStore(&noProgressLookupTimedOutStore{SQLiteStore: store}))
	reclaimed, err := svc.ReclaimTimedOutTasks(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("ReclaimTimedOutTasks: %v", err)
	}
	if reclaimed != 2 {
		t.Fatalf("reclaimed = %d, want 2", reclaimed)
	}

	staleTask, err := store.GetTask(ctx, stale.ID)
	if err != nil {
		t.Fatalf("GetTask stale: %v", err)
	}
	if staleTask.Status != model.TaskStatusTodo {
		t.Fatalf("stale status = %q, want %q", staleTask.Status, model.TaskStatusTodo)
	}

	recentTask, err := store.GetTask(ctx, recentProgress.ID)
	if err != nil {
		t.Fatalf("GetTask recent progress: %v", err)
	}
	if recentTask.Status != model.TaskStatusClaimed {
		t.Fatalf("recent progress status = %q, want %q", recentTask.Status, model.TaskStatusClaimed)
	}

	staleInProgressTask, err := store.GetTask(ctx, staleInProgress.ID)
	if err != nil {
		t.Fatalf("GetTask stale in-progress: %v", err)
	}
	if staleInProgressTask.Status != model.TaskStatusTodo {
		t.Fatalf("stale in-progress status = %q, want %q", staleInProgressTask.Status, model.TaskStatusTodo)
	}
	transitions, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: staleInProgress.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions stale in-progress: %v", err)
	}
	if len(transitions) != 3 {
		t.Fatalf("stale in-progress transition count = %d, want 3: %#v", len(transitions), transitions)
	}
	if transitions[2].FromStatus != string(model.TaskStatusInProgress) || transitions[2].ToStatus != string(model.TaskStatusTodo) {
		t.Fatalf("reclaim transition = %s -> %s, want %s -> %s",
			transitions[2].FromStatus, transitions[2].ToStatus, model.TaskStatusInProgress, model.TaskStatusTodo)
	}

	freshTask, err := store.GetTask(ctx, fresh.ID)
	if err != nil {
		t.Fatalf("GetTask fresh: %v", err)
	}
	if freshTask.Status != model.TaskStatusClaimed {
		t.Fatalf("fresh status = %q, want %q", freshTask.Status, model.TaskStatusClaimed)
	}
}

// TestReclaimTimedOutTasks_FallbackScopesProgressLookup verifies the
// non-TimedOutClaimStore fallback path scopes the per-task progress lookup with
// LoggedAfter (the cutoff) and Limit=1 instead of fetching the task's entire
// progress history just to read the most-recent timestamp (CL5 R4 item 8). It
// also confirms the correctness of the boolean answer: a task with progress
// after the cutoff is kept; a task without is reclaimed.
func TestReclaimTimedOutTasks_FallbackScopesProgressLookup(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	stale, err := baseSvc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "stale"})
	if err != nil {
		t.Fatalf("Create stale: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, stale.ID, "agent-a"); err != nil {
		t.Fatalf("Claim stale: %v", err)
	}
	recent, err := baseSvc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "recent"})
	if err != nil {
		t.Fatalf("Create recent: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, recent.ID, "agent-b"); err != nil {
		t.Fatalf("Claim recent: %v", err)
	}
	staleInProgress, err := baseSvc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "stale in-progress"})
	if err != nil {
		t.Fatalf("Create stale in-progress: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, staleInProgress.ID, "agent-c"); err != nil {
		t.Fatalf("Claim stale in-progress: %v", err)
	}

	oldClaim := time.Now().Add(-35 * time.Minute)
	oldClaimPtr := &oldClaim
	for _, id := range []string{stale.ID, recent.ID} {
		updateTaskLifecycleForServiceTest(t, ctx, store, id, testTaskLifecycleUpdate{claimedAt: &oldClaimPtr})
	}
	inProgress := model.TaskStatusInProgress
	updateTaskLifecycleForServiceTest(t, ctx, store, staleInProgress.ID, testTaskLifecycleUpdate{
		status:    &inProgress,
		claimedAt: &oldClaimPtr,
	})

	// recent has a fresh progress entry (after the cutoff); stale has none.
	now := time.Now()
	fallback := &fallbackReclaimStore{
		Store: store,
		progressByTask: map[string][]model.TaskProgress{
			recent.ID: {{TaskID: recent.ID, LoggedAt: now}},
		},
	}

	svc := NewTaskService(DepsFromFullStore(fallback))
	report, err := svc.ReclaimTimedOutTasksWithReport(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("ReclaimTimedOutTasksWithReport: %v", err)
	}
	if report.Reclaimed != 2 {
		t.Fatalf("Reclaimed = %d, want 2 (claimed and in_progress stale tasks)", report.Reclaimed)
	}

	// Every progress lookup must be scoped: Limit=1 and LoggedAfter set to the
	// cutoff. Full-history scans (Limit=0, zero LoggedAfter) are the regression.
	if len(fallback.progressFilters) == 0 {
		t.Fatal("expected the fallback path to perform at least one progress lookup")
	}
	for i, f := range fallback.progressFilters {
		if f.Limit != 1 {
			t.Errorf("progress filter[%d].Limit = %d, want 1 (scoped lookup, not full history)", i, f.Limit)
		}
		if f.LoggedAfter.IsZero() {
			t.Errorf("progress filter[%d].LoggedAfter is zero, want the reclaim cutoff", i)
		}
	}

	staleTask, err := store.GetTask(ctx, stale.ID)
	if err != nil {
		t.Fatalf("GetTask stale: %v", err)
	}
	if staleTask.Status != model.TaskStatusTodo {
		t.Fatalf("stale status = %q, want %q", staleTask.Status, model.TaskStatusTodo)
	}
	recentTask, err := store.GetTask(ctx, recent.ID)
	if err != nil {
		t.Fatalf("GetTask recent: %v", err)
	}
	if recentTask.Status != model.TaskStatusClaimed {
		t.Fatalf("recent status = %q, want %q (progress after cutoff keeps the claim)", recentTask.Status, model.TaskStatusClaimed)
	}
	staleInProgressTask, err := store.GetTask(ctx, staleInProgress.ID)
	if err != nil {
		t.Fatalf("GetTask stale in-progress: %v", err)
	}
	if staleInProgressTask.Status != model.TaskStatusTodo {
		t.Fatalf("stale in-progress status = %q, want %q", staleInProgressTask.Status, model.TaskStatusTodo)
	}
}

// TestReclaimTimedOutTasks_FallbackReclaimsInProgressWithNilClaimedAt locks in
// the fix for the Go-fallback path skipping stale in_progress tasks that carry a
// nil ClaimedAt. The in_progress lifecycle invariant requires a non-empty
// claimed_by but permits a nil claimed_at, so a nil ClaimedAt must NOT be
// treated as a freshness signal — the task must fall through to the
// progress-recency check (mirroring the SQL path's
// `claimed_at IS NULL OR claimed_at <= ?` predicate).
func TestReclaimTimedOutTasks_FallbackReclaimsInProgressWithNilClaimedAt(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	staleInProgress, err := baseSvc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "stale in-progress nil claimed_at"})
	if err != nil {
		t.Fatalf("Create stale in-progress: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, staleInProgress.ID, "agent-a"); err != nil {
		t.Fatalf("Claim stale in-progress: %v", err)
	}

	// Move to in_progress with an explicitly nil claimed_at while keeping a
	// non-empty claimed_by (the invariant the storage CHECK enforces).
	inProgress := model.TaskStatusInProgress
	claimedBy := "agent-a"
	var nilTime *time.Time
	updateTaskLifecycleForServiceTest(t, ctx, store, staleInProgress.ID, testTaskLifecycleUpdate{
		status:    &inProgress,
		claimedBy: &claimedBy,
		claimedAt: &nilTime,
	})
	got, err := store.GetTask(ctx, staleInProgress.ID)
	if err != nil {
		t.Fatalf("GetTask after setup: %v", err)
	}
	if got.ClaimedAt != nil {
		t.Fatalf("setup precondition failed: ClaimedAt = %v, want nil", got.ClaimedAt)
	}

	// Force the Go-fallback path (no TimedOutClaimStore) so the in-Go
	// freshness check is exercised, not the SQL query.
	fallback := &fallbackReclaimStore{Store: store}
	svc := NewTaskService(DepsFromFullStore(fallback))
	report, err := svc.ReclaimTimedOutTasksWithReport(ctx, 30*time.Minute)
	if err != nil {
		t.Fatalf("ReclaimTimedOutTasksWithReport: %v", err)
	}
	if report.Reclaimed != 1 {
		t.Fatalf("Reclaimed = %d, want 1 (nil-claimed_at in_progress task must be reclaimed)", report.Reclaimed)
	}
	reclaimed, err := store.GetTask(ctx, staleInProgress.ID)
	if err != nil {
		t.Fatalf("GetTask after reclaim: %v", err)
	}
	if reclaimed.Status != model.TaskStatusTodo {
		t.Fatalf("status = %q, want %q", reclaimed.Status, model.TaskStatusTodo)
	}
}

func TestPluginTaskUpdate_ExpectedUpdatedAtDetectsStaleWrite(t *testing.T) {
	_, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	created, err := store.CreateTask(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "E2E OCC task",
	})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}

	serviceReadTime := created.UpdatedAt
	newTitle := "Concurrent Update"
	if _, err := store.UpdateTask(ctx, created.ID, model.UpdateTaskData{
		Title:             &newTitle,
		ExpectedUpdatedAt: &created.UpdatedAt,
	}); err != nil {
		t.Fatalf("concurrent UpdateTask: %v", err)
	}

	staleTitle := "Stale Write"
	_, err = store.UpdateTask(ctx, created.ID, model.UpdateTaskData{
		Title:             &staleTitle,
		ExpectedUpdatedAt: &serviceReadTime,
	})
	if !errors.Is(err, model.ErrConflict) {
		t.Fatalf("expected ErrConflict for stale ExpectedUpdatedAt, got: %v", err)
	}
}

// enterCheckedWorkForTest establishes ordinary post-claim completion evidence.
func enterCheckedWorkForTest(t *testing.T, svc *TaskService, id string) {
	t.Helper()
	if _, err := svc.TransitionTask(t.Context(), id, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "begin checked work"}); err != nil {
		t.Fatal(err)
	}
}

func TestPluginTaskComplete_FromCheckedWorkUsesSingleUpdate(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "Single update complete",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := baseSvc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	enterCheckedWorkForTest(t, baseSvc, task.ID)

	svc := NewTaskService(DepsFromFullStore(&failSecondPluginCompleteUpdateStore{SQLiteStore: store}), WithCompletionDefinitions(NewWorkflowProcessDefinitionLookup(store, "")))
	completed, err := svc.Complete(ctx, task.ID, "agent-alpha", "done in one write")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if completed.Status != model.TaskStatusCompleted {
		t.Fatalf("Status = %q, want %q", completed.Status, model.TaskStatusCompleted)
	}

	reread, err := store.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if reread.Status != model.TaskStatusCompleted {
		t.Fatalf("stored status = %q, want %q", reread.Status, model.TaskStatusCompleted)
	}
}

func TestPluginTaskComplete_FromCheckedWorkLogsCompletionTransition(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "Quick complete",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	enterCheckedWorkForTest(t, svc, task.ID)
	completed, err := svc.Complete(ctx, task.ID, "agent-alpha", "trivial fix")
	if err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if completed.Status != model.TaskStatusCompleted {
		t.Fatalf("Status = %q, want %q", completed.Status, model.TaskStatusCompleted)
	}

	transitions, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 3 {
		t.Fatalf("expected 3 transitions, got %d", len(transitions))
	}
	if transitions[2].FromStatus != string(model.TaskStatusInProgress) || transitions[2].ToStatus != string(model.TaskStatusCompleted) {
		t.Fatalf("completion transition = %s -> %s, want %s -> %s",
			transitions[2].FromStatus, transitions[2].ToStatus, model.TaskStatusInProgress, model.TaskStatusCompleted)
	}
}

func TestPluginTaskTransitionToOwnedStatusRequiresClaimantWhenUnowned(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID: projectID,
		Title:     "claimless transition guard",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusClaimed, Reason: "claimless force", Force: true})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Transition without claimant error = %v, want ErrInvalid", err)
	}

	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim: %v", err)
	}
	inProgress, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress, Reason: "owner preserved"})
	if err != nil {
		t.Fatalf("Transition with existing owner: %v", err)
	}
	if inProgress.ClaimedBy != "agent-alpha" {
		t.Fatalf("ClaimedBy = %q, want preserved agent-alpha", inProgress.ClaimedBy)
	}
}

func TestPluginTaskTransitionNeedsDesignToTodoRequiresAuditedClear(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "needs clear",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "generic update"})
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Transition without design clear error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "design_cleared_by") {
		t.Fatalf("Transition without design clear error = %v, want design_cleared_by guidance", err)
	}
}

func TestPluginTaskTransitionAuditedClearAllowsClaimButNotImplementation(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "clear and implement",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	cleared, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "not required", DesignClear: &TaskDesignClear{Actor: "alice", Reason: "no design needed"}})
	if err != nil {
		t.Fatalf("Transition with design clear: %v", err)
	}
	if cleared.Status != model.TaskStatusTodo {
		t.Fatalf("Status = %q, want todo", cleared.Status)
	}

	transitions, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	var foundClear bool
	for _, tr := range transitions {
		if tr.FromStatus == string(model.TaskStatusNeedsDesign) && tr.ToStatus == string(model.TaskStatusTodo) {
			foundClear = true
			if tr.ChangedBy != "alice" {
				t.Fatalf("design clear ChangedBy = %q, want alice", tr.ChangedBy)
			}
			if !strings.Contains(tr.Reason, "design cleared") {
				t.Fatalf("design clear reason = %q, want design cleared", tr.Reason)
			}
		}
	}
	if !foundClear {
		t.Fatalf("missing needs_design -> todo design-clear transition in %#v", transitions)
	}

	if _, err := svc.Claim(ctx, task.ID, "agent-alpha"); err != nil {
		t.Fatalf("Claim after design clear: %v", err)
	}
	_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusInProgress})
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "does not satisfy approved_design_if_required") {
		t.Fatalf("audited clear must leave design approval required: %v", err)
	}
}

func TestPluginTaskTransitionNeedsDesignAllowedExitsDoNotRequireClear(t *testing.T) {
	targets := []model.TaskStatus{
		model.TaskStatusDesignReady,
		model.TaskStatusEscalated,
		model.TaskStatusCancelled,
	}
	for _, target := range targets {
		t.Run(string(target), func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			projectID := createProjectForPluginTasks(t, store)
			ctx := context.Background()

			task, err := svc.Create(ctx, model.CreateTask{
				ProjectID:   projectID,
				Title:       "allowed exit",
				NeedsDesign: true,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			got, err := svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: target, Reason: "allowed exit"})
			if err != nil {
				t.Fatalf("Transition(%s): %v", target, err)
			}
			if got.Status != target {
				t.Fatalf("Status = %q, want %q", got.Status, target)
			}
		})
	}
}

func TestPluginTaskCompleteFromNeedsDesignStillRejected(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "cannot complete directly",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err = svc.Complete(ctx, task.ID, "agent-alpha", "done")
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Complete from needs_design error = %v, want ErrInvalid", err)
	}
}

func TestPluginTaskDesignClearAuditFailureRollsBack(t *testing.T) {
	baseSvc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := baseSvc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "rollback clear",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	svc := NewTaskService(DepsFromFullStore(&failStatusTransitionStore{SQLiteStore: store}))
	_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{Status: model.TaskStatusTodo, Reason: "not required", DesignClear: &TaskDesignClear{Actor: "alice", Reason: "no design needed"}})
	if err == nil {
		t.Fatal("Transition with failing audit should error")
	}
	if !strings.Contains(err.Error(), "rolled back to needs_design") {
		t.Fatalf("Transition error = %v, want rollback message", err)
	}

	got, err := baseSvc.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get after rollback: %v", err)
	}
	if got.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("Status after rollback = %q, want needs_design", got.Status)
	}
}

func TestPluginTaskDesignClearToClaimedRejected(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "clear must land todo",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for _, tc := range []struct {
		name              string
		claimant          string
		force             bool
		clear             TaskDesignClear
		wantClaimGuidance bool
		wantClearGuidance bool
	}{
		{name: "missing_claimant", clear: TaskDesignClear{Actor: " alice ", Reason: " no design needed "}, wantClaimGuidance: true, wantClearGuidance: true},
		{name: "explicit_claimant", claimant: "agent-alpha", clear: TaskDesignClear{Actor: "alice", Reason: "no design needed"}, wantClearGuidance: true},
		{name: "incomplete_pair", clear: TaskDesignClear{Actor: "alice", Reason: " "}, wantClaimGuidance: true},
		{name: "forced", force: true, clear: TaskDesignClear{Actor: "alice", Reason: "no design needed"}, wantClaimGuidance: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := svc.Get(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			filter := storage.StatusLogFilter{TaskID: task.ID}
			history, err := store.ListStatusTransitions(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			_, err = svc.TransitionTask(ctx, task.ID, TaskTransitionCommand{
				Status: model.TaskStatusClaimed, ClaimedBy: tc.claimant, Force: tc.force,
				Reason: "not required", DesignClear: &tc.clear,
			})
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("transition claimed with design clear error = %v, want ErrInvalid", err)
			}
			if got := strings.Contains(err.Error(), "claim first"); got != tc.wantClaimGuidance {
				t.Errorf("transition error = %q, want claim-first guidance present = %t", err, tc.wantClaimGuidance)
			}
			if got := strings.Contains(err.Error(), "returns the task to todo"); got != tc.wantClearGuidance {
				t.Errorf("transition error = %q, want return-to-todo guidance present = %t", err, tc.wantClearGuidance)
			}
			after, err := svc.Get(ctx, task.ID)
			if err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("refusal changed task: before=%+v after=%+v err=%v", before, after, err)
			}
			rows, err := store.ListStatusTransitions(ctx, filter)
			if err != nil || !reflect.DeepEqual(rows, history) {
				t.Fatalf("refusal changed history: before=%+v after=%+v err=%v", history, rows, err)
			}
		})
	}
}

func TestPluginBatchUpdateNeedsDesignClearBlocked(t *testing.T) {
	cases := []struct {
		name   string
		update func() model.BatchTaskUpdate
	}{
		{
			name: "needs_design_false",
			update: func() model.BatchTaskUpdate {
				needsDesign := false
				return model.BatchTaskUpdate{NeedsDesign: &needsDesign}
			},
		},
		{
			name: "status_todo",
			update: func() model.BatchTaskUpdate {
				status := model.TaskStatusTodo
				return model.BatchTaskUpdate{Status: &status}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, store := newPluginTestTaskService(t)
			projectID := createProjectForPluginTasks(t, store)
			ctx := context.Background()

			task, err := svc.Create(ctx, model.CreateTask{
				ProjectID:   projectID,
				Title:       "bulk clear blocked",
				NeedsDesign: true,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
				ProjectID: projectID,
			}, tc.update(), false)
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("BatchUpdate error = %v, want ErrInvalid", err)
			}
			if affected != 0 {
				t.Fatalf("affected = %d, want 0", affected)
			}
			if !strings.Contains(err.Error(), "bulk update cannot clear a design requirement") {
				t.Fatalf("BatchUpdate error = %v, want bulk-clear guidance", err)
			}

			got, err := svc.Get(ctx, task.ID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.Status != model.TaskStatusNeedsDesign {
				t.Fatalf("status after rejected batch = %q, want needs_design", got.Status)
			}
		})
	}

	t.Run("allowed needs_design exit", func(t *testing.T) {
		svc, store := newPluginTestTaskService(t)
		projectID := createProjectForPluginTasks(t, store)
		ctx := context.Background()

		task, err := svc.Create(ctx, model.CreateTask{
			ProjectID:   projectID,
			Title:       "bulk cancel allowed",
			NeedsDesign: true,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		cancelled := model.TaskStatusCancelled
		affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
			ProjectID: projectID,
		}, model.BatchTaskUpdate{
			Status: &cancelled,
		}, false)
		if err != nil {
			t.Fatalf("BatchUpdate cancelled: %v", err)
		}
		if affected != 1 {
			t.Fatalf("affected = %d, want 1", affected)
		}
		got, err := svc.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Status != model.TaskStatusCancelled {
			t.Fatalf("status = %q, want cancelled", got.Status)
		}
	})

	t.Run("non needs_design still transitions", func(t *testing.T) {
		svc, store := newPluginTestTaskService(t)
		projectID := createProjectForPluginTasks(t, store)
		ctx := context.Background()

		task, err := svc.Create(ctx, model.CreateTask{
			ProjectID: projectID,
			Title:     "bulk blocked allowed",
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}

		blocked := model.TaskStatusBlocked
		affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
			ProjectID: projectID,
		}, model.BatchTaskUpdate{
			Status: &blocked,
		}, false)
		if err != nil {
			t.Fatalf("BatchUpdate blocked: %v", err)
		}
		if affected != 1 {
			t.Fatalf("affected = %d, want 1", affected)
		}
		got, err := svc.Get(ctx, task.ID)
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		if got.Status != model.TaskStatusBlocked {
			t.Fatalf("status = %q, want blocked", got.Status)
		}
	})
}

func TestPluginReleaseNeedsDesignRejected(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	task, err := svc.Create(ctx, model.CreateTask{
		ProjectID:   projectID,
		Title:       "release blocked",
		NeedsDesign: true,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err = svc.Release(ctx, task.ID, taskpolicy.CoordinatorAgentID, "override")
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("Release error = %v, want ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "cannot be released") {
		t.Fatalf("Release error = %v, want release guidance", err)
	}

	got, err := svc.Get(ctx, task.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != model.TaskStatusNeedsDesign {
		t.Fatalf("status after rejected release = %q, want needs_design", got.Status)
	}
}

// TestPluginTaskBatchUpdate_NeedsDesignFlips pins the fix for Issue 1
// in the plugin-local service: BatchUpdate with NeedsDesign=true must
// transition matching tasks to needs_design status (not silently
// no-op). Complements TestBatchUpdateTasksRejectsUnsupportedFields at
// the storage layer — together they prove the field is no longer
// silently dropped.
func TestPluginTaskBatchUpdate_NeedsDesignFlips(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	t1, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "PND1"})
	if err != nil {
		t.Fatalf("Create PND1: %v", err)
	}
	t2, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "PND2"})
	if err != nil {
		t.Fatalf("Create PND2: %v", err)
	}

	needsDesign := true
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		NeedsDesign: &needsDesign,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate NeedsDesign=true: %v", err)
	}
	if affected != 2 {
		t.Errorf("affected = %d, want 2", affected)
	}

	for _, original := range []*model.Task{t1, t2} {
		got, err := svc.Get(ctx, original.ID)
		if err != nil {
			t.Fatalf("Get %s: %v", original.ID, err)
		}
		if got.Status != model.TaskStatusNeedsDesign {
			t.Errorf("task %s status = %q, want %q", got.ID, got.Status, model.TaskStatusNeedsDesign)
		}
	}
}

// TestPluginTaskBatchUpdate_NeedsDesignCombinedWithData proves that the
// residual-NeedsDesign-leak guard works in plugin-local service:
// NeedsDesign=true + Priority=high must apply both without the storage
// layer rejecting the dataUpdate copy.
func TestPluginTaskBatchUpdate_NeedsDesignCombinedWithData(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	created, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Combined"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	needsDesign := true
	high := "high"
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		NeedsDesign: &needsDesign,
		Priority:    &high,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate combined NeedsDesign+Priority: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1", affected)
	}

	got, err := svc.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Status != model.TaskStatusNeedsDesign {
		t.Errorf("status = %q, want needs_design", got.Status)
	}
	if got.Priority != "high" {
		t.Errorf("priority = %q, want high", got.Priority)
	}
}

// TestPluginTaskBatchUpdate_MixedStatusAffectedCount pins the fix for
// the BatchUpdate affected-count reconciliation bug in the
// plugin-local service. Mirrors
// TestTaskBatchUpdate_MixedStatusAffectedCount in the root service per
// feedback_local_cloud_parity for handler symmetry.
//
// Scenario: 3 todo tasks + 2 needs_design tasks, batch update to
// {status: needs_design, priority: high}. Status path transitions only the
// 3 todo tasks (changed=3); storage data-update path applies priority to
// all 5 (storeCount=5). Expected affected = max(3, 5) = 5.
func TestPluginTaskBatchUpdate_MixedStatusAffectedCount(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	// 3 tasks in default "todo" status.
	for i := 0; i < 3; i++ {
		if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Todo task"}); err != nil {
			t.Fatalf("Create todo: %v", err)
		}
	}
	// 2 tasks already in needs_design status.
	for i := 0; i < 2; i++ {
		if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "ND task", NeedsDesign: true}); err != nil {
			t.Fatalf("Create needs_design: %v", err)
		}
	}

	needsDesign := model.TaskStatusNeedsDesign
	high := "high"
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Status:   &needsDesign,
		Priority: &high,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate mixed-status: %v", err)
	}
	if affected != 5 {
		t.Errorf("affected = %d, want 5 (all rows received priority update)", affected)
	}

	// Verify all 5 tasks ended up with status=needs_design and priority=high.
	tasks, err := svc.List(ctx, storage.TaskFilter{ProjectID: projectID})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 5 {
		t.Fatalf("List returned %d tasks, want 5", len(tasks))
	}
	for _, task := range tasks {
		if task.Status != model.TaskStatusNeedsDesign {
			t.Errorf("task %s status = %q, want needs_design", task.ID, task.Status)
		}
		if task.Priority != "high" {
			t.Errorf("task %s priority = %q, want high", task.ID, task.Priority)
		}
	}
}

// TestPluginTaskBatchUpdate_StatusFilterDataAppliesToTransitionedRows
// is the plugin-side mirror of
// TestTaskBatchUpdate_StatusFilterDataAppliesToTransitionedRows. The
// extracted batchupdate runner is shared between the host and plugin
// TaskServices, so the filter-staleness fix must hold in both call
// sites (per feedback_local_cloud_parity for handler symmetry).
//
// Scenario: 3 tasks at status=todo, filter {status: todo}, update
// {status: blocked, priority: high}. All 3 must end up blocked AND
// priority=high. Before the fix, the post-status data update
// re-queried with status=todo and matched zero rows, silently
// dropping the priority on the transitioned subset.
func TestPluginTaskBatchUpdate_StatusFilterDataAppliesToTransitionedRows(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	// 3 tasks in default "todo" status.
	for i := 0; i < 3; i++ {
		if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Todo task"}); err != nil {
			t.Fatalf("Create todo: %v", err)
		}
	}

	blocked := model.TaskStatusBlocked
	high := "high"
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
		Status:    model.TaskStatusTodo,
	}, model.BatchTaskUpdate{
		Status:   &blocked,
		Priority: &high,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate status-filter + status+data: %v", err)
	}
	if affected != 3 {
		t.Errorf("affected = %d, want 3", affected)
	}

	tasks, err := svc.List(ctx, storage.TaskFilter{ProjectID: projectID})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 3 {
		t.Fatalf("List returned %d tasks, want 3", len(tasks))
	}
	for _, task := range tasks {
		if task.Status != model.TaskStatusBlocked {
			t.Errorf("task %s status = %q, want blocked", task.ID, task.Status)
		}
		if task.Priority != "high" {
			t.Errorf("task %s priority = %q, want high (data update must hit transitioned rows)", task.ID, task.Priority)
		}
	}
}

// fakeBatchProcessLookup is a test BatchProcessLookup that returns a
// canned legal transition + status set keyed by project ID. Used by
// parity regression tests to prove the plugin BatchUpdate now consults
// a project-aware process lookup when one is configured (matching the
// host's processResolver behavior).
//
// resolvedProjects names the project IDs for which the lookup considers
// itself to have resolved a process; for other projects both methods
// return (false, false) so the adapter falls back to the static
// SDLC set. This mirrors the production case where a project's
// process_name is missing or unloadable.
type fakeBatchProcessLookup struct {
	statuses         map[string]bool
	transitions      map[string]map[string]bool // from -> to -> allowed
	resolvedProjects map[string]bool            // empty == every project resolves
}

func (f *fakeBatchProcessLookup) resolves(projectID string) bool {
	if len(f.resolvedProjects) == 0 {
		return true
	}
	return f.resolvedProjects[projectID]
}

func (f *fakeBatchProcessLookup) IsValidStatus(_ context.Context, projectID string, status string) (bool, bool) {
	if !f.resolves(projectID) {
		return false, false
	}
	return f.statuses[status], true
}

func (f *fakeBatchProcessLookup) IsLegalTransition(_ context.Context, projectID string, from, to string) (bool, bool) {
	if !f.resolves(projectID) {
		return false, false
	}
	if f.transitions == nil {
		return false, true
	}
	return f.transitions[from][to], true
}

// TestPluginTaskBatchUpdate_AcceptsCustomProcessTransitionWithLookup
// pins the plugin-side parity guarantee: when configured with a
// BatchProcessLookup, BatchUpdate consults the project-aware process
// instead of falling back to the static SDLC ValidTransition map.
//
// Before this fix the plugin's BatchUpdate hard-coded validation
// against the static `transitions` map (todo → claimed,
// needs_design, blocked). A project whose process declared
// `todo → in_progress` legal would have BatchUpdate succeed via the
// host service but fail via the plugin service.
//
// Companion test
// TestMultiProcess_BatchUpdateAcceptsCustomProcessState in
// internal/service/multi_process_test.go pins the same parity bit on
// the host side. Both must succeed for parity to hold.
func TestPluginTaskBatchUpdate_AcceptsCustomProcessTransitionWithLookup(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := pluginsqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Use ready_for_implementation as the lookup-authorized transition target.
	// It is (a) NOT reachable from todo under the static transition map, so
	// the call only succeeds via the BatchProcessLookup (the bit under test),
	// (b) a CLAIMLESS-legal status, so it does not collide with the universal
	// in_progress non-empty-claimed_by lifecycle invariant (the invariant is
	// process-agnostic, so a claimless in_progress is rejected even for
	// custom processes), and (c) within the plugin store's status CHECK
	// constraint set (a fully custom state name like "processing" is rejected
	// by that CHECK).
	lookup := &fakeBatchProcessLookup{
		statuses: map[string]bool{
			"todo":                     true,
			"ready_for_implementation": true,
		},
		transitions: map[string]map[string]bool{
			"todo": {"ready_for_implementation": true},
		},
	}
	svc := NewTaskService(DepsFromFullStore(store), WithBatchProcessLookup(lookup))
	ctx := context.Background()
	projectID := createProjectForPluginTasks(t, store)

	// Create two tasks in the default `todo` status.
	for i := 0; i < 2; i++ {
		if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Custom-process task"}); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	// `todo → ready_for_implementation` is NOT in the plugin's static
	// `transitions` map. Without the BatchProcessLookup the call
	// would fail with "cannot transition from \"todo\" to
	// \"ready_for_implementation\"". With it, the lookup authorizes the
	// transition and the call succeeds.
	rfi := model.TaskStatusReadyForImplementation
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Status: &rfi,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate to custom-process transition: %v", err)
	}
	if affected != 2 {
		t.Errorf("affected = %d, want 2", affected)
	}

	// Verify both tasks ended up in ready_for_implementation.
	tasks, err := svc.List(ctx, storage.TaskFilter{ProjectID: projectID})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, task := range tasks {
		if task.Status != model.TaskStatusReadyForImplementation {
			t.Errorf("task %s status = %q, want ready_for_implementation", task.ID, task.Status)
		}
	}
}

// TestPluginTaskBatchUpdate_ResolvedProcessDenialIsAuthoritative pins
// the tri-state semantics: when the BatchProcessLookup resolves the
// project's process (returns resolved=true) but denies the transition
// (allowed=false), the call MUST be rejected — the static fallback map
// is bypassed entirely. Without this guard a project process that
// intentionally excludes a static-valid edge (e.g., blocking
// `todo → claimed` because the process requires
// `todo → planning → claimed`) would silently pass through.
//
// The host's processResolver path has the same authoritative-when-
// resolved semantics; this test ensures the plugin matches.
func TestPluginTaskBatchUpdate_ResolvedProcessDenialIsAuthoritative(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := pluginsqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Lookup that resolves the project's process but declares NO
	// transitions legal. `todo → claimed` is in the static map and
	// would succeed without the lookup; the lookup must block it.
	lookup := &fakeBatchProcessLookup{
		statuses: map[string]bool{
			"todo":    true,
			"claimed": true,
		},
		transitions: map[string]map[string]bool{},
	}
	svc := NewTaskService(DepsFromFullStore(store), WithBatchProcessLookup(lookup))
	ctx := context.Background()
	projectID := createProjectForPluginTasks(t, store)

	if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Tri-state task"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	claimed := model.TaskStatusClaimed
	_, err = svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Status: &claimed,
	}, false)
	if err == nil {
		t.Fatal("expected rejection: lookup resolved and denied transition; static fallback must NOT apply")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

// TestPluginTaskBatchUpdate_UnresolvedProjectFallsBackToStatic
// proves the negative half of tri-state semantics: when the lookup
// returns resolved=false (no process available for this project),
// the adapter falls back to the static SDLC map so existing
// non-process call sites keep working. Mirrors the test above by
// using the same lookup but with a project ID the lookup will not
// claim to resolve.
func TestPluginTaskBatchUpdate_UnresolvedProjectFallsBackToStatic(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := pluginsqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	projectID := createProjectForPluginTasks(t, store)
	// Lookup that explicitly does NOT resolve this project. The
	// adapter must fall back to the static SDLC transitions, which
	// allow `todo → needs_design`.
	lookup := &fakeBatchProcessLookup{
		resolvedProjects: map[string]bool{
			"some-other-project": true,
		},
	}
	svc := NewTaskService(DepsFromFullStore(store), WithBatchProcessLookup(lookup))
	ctx := context.Background()

	if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Unresolved-project task"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	needsDesign := model.TaskStatusNeedsDesign
	affected, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Status: &needsDesign,
	}, false)
	if err != nil {
		t.Fatalf("BatchUpdate fallback path: %v", err)
	}
	if affected != 1 {
		t.Errorf("affected = %d, want 1 (fallback static map allows todo → needs_design)", affected)
	}
}

// TestPluginTaskBatchUpdate_RejectsCustomProcessTransitionWithoutLookup
// is the negative control for the parity test above: without a
// BatchProcessLookup configured, the plugin BatchUpdate falls back
// to the static `transitions` map and rejects todo → in_progress.
// This guards the fallback semantics — the lookup is an opt-in
// extension, not a replacement.
func TestPluginTaskBatchUpdate_RejectsCustomProcessTransitionWithoutLookup(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Fallback task"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	inProgress := model.TaskStatusInProgress
	_, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Status: &inProgress,
	}, false)
	if err == nil {
		t.Fatal("expected fallback rejection of todo → in_progress without lookup")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}
}

// TestPluginTaskBatchUpdate_RejectsUnsupportedFields pins the
// unsupported-fields guard: the plugin model.BatchTaskUpdate has
// Description and AcceptanceCriteria fields (single-task-only). The
// batch storage path silently drops them; these are routed through the
// shared runner's UnsupportedFields hook so the call is rejected with
// a clear error before any lifecycle mutation, rather than silently
// dropping the fields and confusing the caller.
func TestPluginTaskBatchUpdate_RejectsUnsupportedFields(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	if _, err := svc.Create(ctx, model.CreateTask{ProjectID: projectID, Title: "Unsupported fields test"}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	high := "high"
	description := "should not be applied"
	_, err := svc.BatchUpdate(ctx, model.BatchTaskFilter{
		ProjectID: projectID,
	}, model.BatchTaskUpdate{
		Priority:    &high,
		Description: &description,
	}, false)
	if err == nil {
		t.Fatal("expected rejection of batch update with Description")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got %v", err)
	}

	// Verify the task was not mutated.
	tasks, err := svc.List(ctx, storage.TaskFilter{ProjectID: projectID})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("len(tasks) = %d, want 1", len(tasks))
	}
	if tasks[0].Priority == "high" {
		t.Errorf("priority was mutated to high despite rejection")
	}
	if tasks[0].Description == description {
		t.Errorf("description was mutated despite rejection")
	}
}
