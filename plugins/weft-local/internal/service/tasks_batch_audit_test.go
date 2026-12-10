package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// seedClaimedTasks creates N tasks under projectID and claims each so the
// claimed -> in_progress transition the batch test drives is legal. It returns
// the created task IDs.
func seedClaimedTasks(t *testing.T, svc *TaskService, projectID string, n int) []string {
	t.Helper()
	ctx := context.Background()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		task, err := svc.Create(ctx, model.CreateTask{
			ProjectID: projectID,
			Title:     "batch audit task",
		})
		if err != nil {
			t.Fatalf("Create %d: %v", i, err)
		}
		if _, err := svc.Claim(ctx, task.ID, "batch-audit-agent"); err != nil {
			t.Fatalf("Claim %d: %v", i, err)
		}
		ids = append(ids, task.ID)
	}
	return ids
}

// assertBatchTransitionLogged asserts that the status log for taskID contains a
// claimed -> in_progress transition recorded by the batch path (reason
// batchTransitionReason, changed by the system agent).
func assertBatchTransitionLogged(t *testing.T, store *pluginsqlite.SQLiteStore, taskID string) {
	t.Helper()
	ctx := context.Background()
	logs, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskID})
	if err != nil {
		t.Fatalf("ListStatusTransitions(%s): %v", taskID, err)
	}
	for _, l := range logs {
		if l.FromStatus == string(model.TaskStatusClaimed) &&
			l.ToStatus == string(model.TaskStatusInProgress) &&
			l.Reason == batchTransitionReason &&
			l.ChangedBy == model.SystemAgentID {
			return
		}
	}
	t.Fatalf("task %s: no batch claimed->in_progress status_log entry found; got %+v", taskID, logs)
}

type recordingStatusLogStore struct {
	createCalls []model.CreateStatusTransition
}

func (s *recordingStatusLogStore) CreateStatusTransition(_ context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	s.createCalls = append(s.createCalls, p)
	return &model.StatusTransition{
		ID:         fmt.Sprintf("status-log-%d", len(s.createCalls)),
		TaskID:     p.TaskID,
		FromStatus: p.FromStatus,
		ToStatus:   p.ToStatus,
		ChangedBy:  p.ChangedBy,
		ChangedAt:  time.Now().UTC(),
		Reason:     p.Reason,
	}, nil
}

func (s *recordingStatusLogStore) ListStatusTransitions(context.Context, storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return []model.StatusTransition{}, nil
}

type recordingBatchStatusLogStore struct {
	recordingStatusLogStore
	batchCalls [][]model.CreateStatusTransition
	failAt     int
}

func (s *recordingBatchStatusLogStore) BatchCreateStatusTransitions(_ context.Context, ps []model.CreateStatusTransition) error {
	cp := append([]model.CreateStatusTransition(nil), ps...)
	s.batchCalls = append(s.batchCalls, cp)
	if s.failAt > 0 && s.failAt <= len(ps) {
		return fmt.Errorf("injected batch status-log failure at entry %d", s.failAt)
	}
	return nil
}

func runBatchUpdateWithStatusLog(t *testing.T, statusLog storage.StatusLogStore, n int) []string {
	t.Helper()
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()
	ids := seedClaimedTasks(t, svc, projectID, n)
	svc.deps.Audit.StatusLog = statusLog

	newStatus := model.TaskStatusBlocked
	affected, err := svc.BatchUpdate(ctx,
		model.BatchTaskFilter{ProjectID: projectID, Status: model.TaskStatusClaimed},
		model.BatchTaskUpdate{Status: &newStatus},
		false,
	)
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if affected != n {
		t.Fatalf("affected = %d, want %d", affected, n)
	}
	return ids
}

func assertBatchAuditEntries(t *testing.T, got []model.CreateStatusTransition, ids []string) {
	t.Helper()
	if len(got) != len(ids) {
		t.Fatalf("batch entries = %d, want %d: %+v", len(got), len(ids), got)
	}
	wantIDs := make(map[string]bool, len(ids))
	for _, id := range ids {
		wantIDs[id] = true
	}
	for _, entry := range got {
		if !wantIDs[entry.TaskID] {
			t.Fatalf("unexpected batch audit task ID %q in %+v", entry.TaskID, got)
		}
		delete(wantIDs, entry.TaskID)
		if entry.FromStatus != string(model.TaskStatusClaimed) {
			t.Fatalf("from_status = %q, want %q", entry.FromStatus, model.TaskStatusClaimed)
		}
		if entry.ToStatus != string(model.TaskStatusBlocked) {
			t.Fatalf("to_status = %q, want %q", entry.ToStatus, model.TaskStatusBlocked)
		}
		if entry.ChangedBy != model.SystemAgentID {
			t.Fatalf("changed_by = %q, want %q", entry.ChangedBy, model.SystemAgentID)
		}
		if entry.Reason != batchTransitionReason {
			t.Fatalf("reason = %q, want %q", entry.Reason, batchTransitionReason)
		}
	}
	if len(wantIDs) > 0 {
		t.Fatalf("missing batch audit task IDs: %+v", wantIDs)
	}
}

func assertSummaryAuditEntry(t *testing.T, got model.CreateStatusTransition, ids []string, n int, wantChangedBy string) {
	t.Helper()
	knownTask := false
	for _, id := range ids {
		if got.TaskID == id {
			knownTask = true
			break
		}
	}
	if !knownTask {
		t.Fatalf("summary task_id = %q, want one of %+v", got.TaskID, ids)
	}
	if got.FromStatus != string(model.TaskStatusClaimed) {
		t.Fatalf("summary from_status = %q, want %q", got.FromStatus, model.TaskStatusClaimed)
	}
	if got.ToStatus != string(model.TaskStatusBlocked) {
		t.Fatalf("summary to_status = %q, want %q", got.ToStatus, model.TaskStatusBlocked)
	}
	if got.ChangedBy != wantChangedBy {
		t.Fatalf("summary changed_by = %q, want %q", got.ChangedBy, wantChangedBy)
	}
	if !strings.Contains(got.Reason, batchTransitionReason) || !strings.Contains(got.Reason, fmt.Sprintf("%d", n)) {
		t.Fatalf("summary reason = %q, want batch reason and count %d", got.Reason, n)
	}
	if got.Reason == batchTransitionReason {
		t.Fatalf("summary reason must not look like a per-task audit entry: %q", got.Reason)
	}
}

func TestBatchAuditHeterogeneousFallbackWritesSelfDescribingSummary(t *testing.T) {
	statusLog := &recordingStatusLogStore{}
	auditor := taskAuditor{
		ports:  AuditPorts{StatusLog: statusLog},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	entries := []model.CreateStatusTransition{
		{TaskID: "task-claimed-1", FromStatus: string(model.TaskStatusClaimed), ToStatus: string(model.TaskStatusInProgress), ChangedBy: model.SystemAgentID},
		{TaskID: "task-blocked-1", FromStatus: string(model.TaskStatusBlocked), ToStatus: string(model.TaskStatusCancelled), ChangedBy: model.SystemAgentID},
		{TaskID: "task-claimed-2", FromStatus: string(model.TaskStatusClaimed), ToStatus: string(model.TaskStatusInProgress), ChangedBy: model.SystemAgentID},
	}

	auditor.logTransitionsBatch(context.Background(), entries)

	if len(statusLog.createCalls) != 1 {
		t.Fatalf("CreateStatusTransition calls = %d, want one summary entry; calls=%+v", len(statusLog.createCalls), statusLog.createCalls)
	}
	summary := statusLog.createCalls[0]
	if summary.FromStatus != "" {
		t.Fatalf("summary from_status = %q, want empty for heterogeneous summary", summary.FromStatus)
	}
	if summary.ToStatus != "" {
		t.Fatalf("summary to_status = %q, want empty for heterogeneous summary", summary.ToStatus)
	}
	if summary.ChangedBy != model.SystemAgentID {
		t.Fatalf("summary changed_by = %q, want %q", summary.ChangedBy, model.SystemAgentID)
	}
	if !strings.Contains(summary.Reason, batchTransitionReason) || !strings.Contains(summary.Reason, "3") {
		t.Fatalf("summary reason = %q, want batch reason and total count 3", summary.Reason)
	}

	prefix := fmt.Sprintf("%s summary: %d transitions; pairs=", batchTransitionReason, len(entries))
	if !strings.HasPrefix(summary.Reason, prefix) {
		t.Fatalf("summary reason = %q, want prefix %q", summary.Reason, prefix)
	}
	type expectedPair struct {
		From  string `json:"from"`
		To    string `json:"to"`
		Count int    `json:"count"`
	}
	var got []expectedPair
	if err := json.Unmarshal([]byte(strings.TrimPrefix(summary.Reason, prefix)), &got); err != nil {
		t.Fatalf("unmarshal summary pairs from %q: %v", summary.Reason, err)
	}
	want := []expectedPair{
		{From: string(model.TaskStatusBlocked), To: string(model.TaskStatusCancelled), Count: 1},
		{From: string(model.TaskStatusClaimed), To: string(model.TaskStatusInProgress), Count: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("summary pairs = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("summary pair[%d] = %+v, want %+v (all pairs=%+v)", i, got[i], want[i], got)
		}
	}
}

func TestBatchAuditSummaryUsesFirstEntryChangedBy(t *testing.T) {
	statusLog := &recordingStatusLogStore{}
	auditor := taskAuditor{
		ports:  AuditPorts{StatusLog: statusLog},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	entries := []model.CreateStatusTransition{
		{
			TaskID:     "task-agent-owned",
			FromStatus: string(model.TaskStatusClaimed),
			ToStatus:   string(model.TaskStatusInProgress),
			ChangedBy:  "batch-agent-1",
		},
		{
			TaskID:     "task-system-owned",
			FromStatus: string(model.TaskStatusBlocked),
			ToStatus:   string(model.TaskStatusCancelled),
			ChangedBy:  model.SystemAgentID,
		},
	}

	auditor.logTransitionsBatch(context.Background(), entries)

	if len(statusLog.createCalls) != 1 {
		t.Fatalf("CreateStatusTransition calls = %d, want one summary entry; calls=%+v", len(statusLog.createCalls), statusLog.createCalls)
	}
	if got, want := statusLog.createCalls[0].ChangedBy, "batch-agent-1"; got != want {
		t.Fatalf("summary changed_by = %q, want %q", got, want)
	}
}

// TestBatchUpdate_BulkPath_WritesStatusLog pins that batch status transitions
// taken through the bulk lifecycle path write an audit-trail entry per task,
// matching the single-task transition contract.
func TestBatchUpdate_BulkPath_WritesStatusLog(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	const N = 4
	ids := seedClaimedTasks(t, svc, projectID, N)

	newStatus := model.TaskStatusInProgress
	affected, err := svc.BatchUpdate(ctx,
		model.BatchTaskFilter{ProjectID: projectID, Status: model.TaskStatusClaimed},
		model.BatchTaskUpdate{Status: &newStatus},
		false,
	)
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if affected != N {
		t.Fatalf("affected = %d, want %d", affected, N)
	}
	for _, id := range ids {
		assertBatchTransitionLogged(t, store, id)
	}
}

func TestBatchUpdate_BulkAuditBatchFailureWritesSummaryOnly(t *testing.T) {
	const n = 4
	statusLog := &recordingBatchStatusLogStore{failAt: 2}

	ids := runBatchUpdateWithStatusLog(t, statusLog, n)

	if len(statusLog.batchCalls) != 1 {
		t.Fatalf("BatchCreateStatusTransitions calls = %d, want 1", len(statusLog.batchCalls))
	}
	assertBatchAuditEntries(t, statusLog.batchCalls[0], ids)
	if len(statusLog.createCalls) != 1 {
		t.Fatalf("CreateStatusTransition calls = %d, want one summary entry; calls=%+v", len(statusLog.createCalls), statusLog.createCalls)
	}
	assertSummaryAuditEntry(t, statusLog.createCalls[0], ids, n, model.SystemAgentID)
}

func TestBatchUpdate_BulkAuditHappyPathUsesBatchStatusLogStore(t *testing.T) {
	const n = 3
	statusLog := &recordingBatchStatusLogStore{}

	ids := runBatchUpdateWithStatusLog(t, statusLog, n)

	if len(statusLog.batchCalls) != 1 {
		t.Fatalf("BatchCreateStatusTransitions calls = %d, want 1", len(statusLog.batchCalls))
	}
	assertBatchAuditEntries(t, statusLog.batchCalls[0], ids)
	if len(statusLog.createCalls) != 0 {
		t.Fatalf("CreateStatusTransition calls = %d, want 0; calls=%+v", len(statusLog.createCalls), statusLog.createCalls)
	}
}

func TestBatchUpdate_BulkAuditStatusLogOnlyWritesSummaryOnly(t *testing.T) {
	const n = 3
	statusLog := &recordingStatusLogStore{}

	ids := runBatchUpdateWithStatusLog(t, statusLog, n)

	if len(statusLog.createCalls) != 1 {
		t.Fatalf("CreateStatusTransition calls = %d, want one summary entry; calls=%+v", len(statusLog.createCalls), statusLog.createCalls)
	}
	assertSummaryAuditEntry(t, statusLog.createCalls[0], ids, n, model.SystemAgentID)
}

// TestBatchUpdate_PerRowPath_WritesStatusLog pins the same audit-trail
// guarantee for the per-row lifecycle path, exercised by configuring a
// lifecycle store that does not satisfy the bulk interface.
func TestBatchUpdate_PerRowPath_WritesStatusLog(t *testing.T) {
	svc, store := newPluginTestTaskService(t)
	// Force the per-row lifecycle path: the wrapper exposes only
	// TaskLifecycleStore, so the adapter's bulk-capability assertion fails and
	// the runner falls back to ApplyStatusTransition per task.
	svc.deps.Lifecycle.LifecycleStore = &nonBulkTaskLifecycleStore{TaskLifecycleStore: store}

	projectID := createProjectForPluginTasks(t, store)
	ctx := context.Background()

	const N = 3
	ids := seedClaimedTasks(t, svc, projectID, N)

	newStatus := model.TaskStatusInProgress
	affected, err := svc.BatchUpdate(ctx,
		model.BatchTaskFilter{ProjectID: projectID, Status: model.TaskStatusClaimed},
		model.BatchTaskUpdate{Status: &newStatus},
		false,
	)
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if affected != N {
		t.Fatalf("affected = %d, want %d", affected, N)
	}
	for _, id := range ids {
		assertBatchTransitionLogged(t, store, id)
	}
}
