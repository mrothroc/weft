package storeinit

import (
	"context"
	"errors"
	"fmt"
	"time"

	coreknowledge "wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// emptyReadStore represents no persisted rows without a SQL handle or schema.
// Methods are explicit so interface growth cannot fall through to an opener.
type emptyReadStore struct{}

var errEmptyReadMutation = errors.New("cannot mutate an empty read view")
var _ storage.Store = (*emptyReadStore)(nil)
var _ storage.ReleaseReviewStore = (*emptyReadStore)(nil)
var _ storage.WorkspaceStore = (*emptyReadStore)(nil)
var _ storage.EscalationOutboxStore = (*emptyReadStore)(nil)

func (s *emptyReadStore) Close() error {
	return nil
}

func (s *emptyReadStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return errEmptyReadMutation
}

// WithReadTx runs fn on the store itself: every read it serves is already empty.
func (s *emptyReadStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	return fn(s)
}

func (s *emptyReadStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListProjects(ctx context.Context, filter storage.ProjectFilter) ([]model.Project, error) {
	return []model.Project{}, nil
}

func (s *emptyReadStore) GetProject(ctx context.Context, id string) (*model.Project, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteProject(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	return []model.Release{}, nil
}

func (s *emptyReadStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteRelease(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListEpics(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	return []model.Epic{}, nil
}

func (s *emptyReadStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteEpic(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListJourneys(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	return []model.Journey{}, nil
}

func (s *emptyReadStore) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteJourney(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	return []model.Task{}, nil
}

func (s *emptyReadStore) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	return []model.Task{}, nil
}

func (s *emptyReadStore) CountReleaseTasksByStatus(context.Context, string) (map[model.TaskStatus]int, error) {
	return map[model.TaskStatus]int{}, nil
}

func (s *emptyReadStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteTask(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	return 0, errEmptyReadMutation
}

func (s *emptyReadStore) ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) ListDesigns(ctx context.Context, filter storage.DesignFilter) ([]model.Design, error) {
	return []model.Design{}, nil
}

func (s *emptyReadStore) GetDesign(ctx context.Context, id string) (*model.Design, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteDesign(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteTaskDependency(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	return []model.TaskDependency{}, nil
}

func (s *emptyReadStore) HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error) {
	return false, nil
}

func (s *emptyReadStore) CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) DeleteReleaseDependency(ctx context.Context, id string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	return []model.ReleaseDependency{}, nil
}

func (s *emptyReadStore) HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error) {
	return false, nil
}

func (s *emptyReadStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error) {
	return nil, nil
}

func (s *emptyReadStore) ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	return []model.ReviewResult{}, nil
}

func (s *emptyReadStore) AdmitReleaseReviewAttempt(ctx context.Context, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) BindReleaseReviewAttemptScope(ctx context.Context, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) FinalizeReleaseReviewAttempt(ctx context.Context, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) LatestReleaseReviewAttempt(ctx context.Context, releaseID, slot string) (*model.ReleaseReviewAttempt, error) {
	return nil, nil
}

// LatestReleaseReviewAttempts reports no rows. The empty read view cannot hold
// weft-local attempt rows, so the truthful answer is an empty list, not an
// unavailable read; the deploy path then takes the unchanged version 1 path.
func (s *emptyReadStore) LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error) {
	return nil, nil
}

func (s *emptyReadStore) FindCompletedReleaseReviewResult(ctx context.Context, releaseID, slot, inputDigest string) (*model.ReviewResult, error) {
	return nil, nil
}

func (s *emptyReadStore) AcquireReleaseProducerLock(ctx context.Context, releaseID string) (func(), error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return []model.StatusTransition{}, nil
}

func (s *emptyReadStore) GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UpdateAgentLastSeen(ctx context.Context, name string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) IncrementAgentTasksCompleted(ctx context.Context, name string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) GetAgent(ctx context.Context, name string) (*model.Agent, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) GetAgentByID(ctx context.Context, id string) (*model.Agent, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) ListAgents(ctx context.Context) ([]model.Agent, error) {
	return []model.Agent{}, nil
}

func (s *emptyReadStore) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) ListTaskProgress(ctx context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	return []model.TaskProgress{}, nil
}

func (s *emptyReadStore) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	return []model.WorkLog{}, nil
}

func (s *emptyReadStore) ListDecisions(ctx context.Context, filter storage.DecisionFilter) ([]model.Decision, error) {
	return []model.Decision{}, nil
}

func (s *emptyReadStore) GetDecision(ctx context.Context, id string) (*model.Decision, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) CreateDecision(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) SearchDecisions(ctx context.Context, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	return []model.Decision{}, nil
}

func (s *emptyReadStore) SupersedeDecision(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) CreateRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) ListRelationships(ctx context.Context, filter storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	return []model.KnowledgeRelationship{}, nil
}

func (s *emptyReadStore) SearchKnowledge(ctx context.Context, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	if filter.DesignReview {
		return nil, model.ErrServiceUnavailable
	}
	return &model.SearchResult{Items: []model.SearchItem{}, Query: query, Message: coreknowledge.SearchResultMessage(0, 0)}, nil
}

func (s *emptyReadStore) GetKnowledgeContext(ctx context.Context, entityID, entityType string) (*model.ContextResult, error) {
	return &model.ContextResult{Topic: entityID, Items: []model.ContextItem{}, Relationships: []model.KnowledgeRelationship{}}, nil
}

func (s *emptyReadStore) ListDecisionHistory(ctx context.Context, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	return []model.HistoryEntry{}, nil
}

func (s *emptyReadStore) BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) ListWorkSessions(ctx context.Context, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	return []model.WorkSession{}, nil
}

func (s *emptyReadStore) CreateWorkspace(ctx context.Context, p model.CreateWorkspace) (*model.Workspace, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) GetWorkspaceByName(ctx context.Context, name string) (*model.Workspace, error) {
	return nil, model.ErrNotFound
}

func (s *emptyReadStore) ListWorkspaces(ctx context.Context) ([]model.Workspace, error) {
	return []model.Workspace{}, nil
}

func (s *emptyReadStore) AssignWorkspace(ctx context.Context, name, projectID string) (*model.WorkspaceAssignment, error) {
	return nil, errEmptyReadMutation
}

func (s *emptyReadStore) UnassignWorkspace(ctx context.Context, name, projectID string) error {
	return errEmptyReadMutation
}

func (s *emptyReadStore) ListWorkspaceAssignments(ctx context.Context, name string) ([]model.WorkspaceAssignment, error) {
	return []model.WorkspaceAssignment{}, nil
}

// EmptyEscalationOutbox serves pending reads when the selected SDLC file is absent.
func EmptyEscalationOutbox() storage.EscalationOutboxStore { return &emptyReadStore{} }

func (s *emptyReadStore) ListPendingEscalations(ctx context.Context, after string, limit int) ([]storage.PendingEscalation, error) {
	if limit < 1 || limit > 1000 {
		return nil, fmt.Errorf("pending escalation limit must be 1..1000: %w", model.ErrInvalid)
	}
	return []storage.PendingEscalation{}, nil
}

func (s *emptyReadStore) DeliverPendingEscalation(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
	return errEmptyReadMutation
}

var _ storage.QueueReader = (*emptyReadStore)(nil)

func (s *emptyReadStore) ListQueueRows(ctx context.Context, f storage.QueueReadFilter) ([]storage.QueueReadRow, error) {
	if f.Limit < 1 || f.Offset < 0 {
		return nil, fmt.Errorf("queue read requires a positive limit and nonnegative offset: %w", model.ErrInvalid)
	}
	return []storage.QueueReadRow{}, nil
}
