package storage

import (
	"context"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/taskaudit"
)

// Store is the top-level storage interface that combines all entity stores
// with transaction support and lifecycle management.
type Store interface {
	ProjectStore
	ReleaseStore
	EpicStore
	JourneyStore
	TaskStore
	TaskLifecycleStore
	DesignStore
	TaskDependencyStore
	ReleaseDependencyStore
	ReviewResultStore
	StatusLogStore
	AgentStore
	TaskProgressStore
	WorkLogStore
	DecisionStore
	DecisionSupersessionStore
	KnowledgeStore
	WorkSessionStore
	WithTx(ctx context.Context, fn func(Store) error) error
	Close() error
}

// InterchangeImportStore is a narrow optional port for the import idempotency
// ledger. It intentionally stays out of Store so only callers that need
// transactional import bookkeeping depend on it.
type InterchangeImportStore interface {
	GetInterchangeImport(ctx context.Context, envelopeSHA256 string) (*model.InterchangeImport, error)
	CreateInterchangeImport(ctx context.Context, p model.CreateInterchangeImport) (*model.InterchangeImport, error)
}

// InterchangeRestoreStore is the narrow transactional port used only while
// reconstructing an exported graph. Restore methods preserve wire state
// verbatim and deliberately bypass user-facing authoring invariants: import is
// reproduction, not a new knowledge mutation.
type InterchangeRestoreStore interface {
	RestoreDecisionSupersededBy(ctx context.Context, decisionID, replacementID string) error
	RestoreSupersedesRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error)
}

// ProjectStore defines CRUD operations for projects.
type ProjectStore interface {
	ListProjects(ctx context.Context, filter ProjectFilter) ([]model.Project, error)
	GetProject(ctx context.Context, id string) (*model.Project, error)
	CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error)
	UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error)
	DeleteProject(ctx context.Context, id string) error
}

// ProjectFilter specifies criteria for listing projects.
//
// Status filters on a single status (eq). Statuses filters on any of several
// statuses (IN). When both are set, a project must match Status AND be one of
// Statuses; in practice callers set exactly one. Statuses provides multi-status
// filter parity with the cloud surface.
type ProjectFilter struct {
	Status   string   `json:"status,omitempty"`
	Statuses []string `json:"statuses,omitempty"`
	Limit    int      `json:"limit,omitempty"`
	Offset   int      `json:"offset,omitempty"`
}

// ReleaseStore defines CRUD operations for releases.
type ReleaseStore interface {
	ListReleases(ctx context.Context, filter ReleaseFilter) ([]model.Release, error)
	GetRelease(ctx context.Context, id string) (*model.Release, error)
	CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error)
	UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error)
	DeleteRelease(ctx context.Context, id string) error

	// LatestReleaseReviewAttempts lists the highest-sequence attempt per
	// reviewer slot for one release, ordered by slot. It is a required read:
	// the deploy path uses it both to render release evidence and to choose the
	// version 2 review policy, so a release with any attempt row is never
	// judged by the version 1 path. A read error refuses the deploy; there is
	// no "store lacks the read" branch.
	LatestReleaseReviewAttempts(ctx context.Context, releaseID string) ([]model.ReleaseReviewAttempt, error)
}

// ReleaseCodeDeferralAuditWriter is available on the local transaction store.
type ReleaseCodeDeferralAuditWriter interface {
	AppendReleaseCodeDeferralAudits(ctx context.Context, drafts []releasecode.DeferralAuditDraft, at time.Time) error
}

// ReleaseFilter specifies criteria for listing releases.
// By default, archived releases are excluded from results.
// Set IncludeArchived to true to include them.
//
// Status semantics:
//   - Status (single string) is the back-compat single-value filter.
//   - Statuses ([]string) is the multi-value filter — when non-empty,
//     storage emits WHERE status IN (...) natively, eliminating the
//     adapter-side retrieval loop that an earlier hotfix had to
//     introduce because the storage only accepted a single value.
//   - Precedence: when both Status and Statuses are set, Statuses wins
//     (the multi-value filter is the explicit caller intent).
//   - When Statuses is non-empty, IncludeArchived is implicitly ignored
//     because the caller is being explicit about which statuses to
//     return — if "archived" is one of them, archived rows are returned;
//     otherwise they are not.
type ReleaseFilter struct {
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs      []string `json:"-"`
	ProjectID       string   `json:"project_id,omitempty"`
	Status          string   `json:"status,omitempty"`
	Statuses        []string `json:"statuses,omitempty"`
	Label           string   `json:"label,omitempty"` // exact-match filter on a single label
	IncludeArchived bool     `json:"include_archived,omitempty"`
	Limit           int      `json:"limit,omitempty"`
	Offset          int      `json:"offset,omitempty"`
}

// EpicStore defines CRUD operations for epics.
type EpicStore interface {
	ListEpics(ctx context.Context, filter EpicFilter) ([]model.Epic, error)
	GetEpic(ctx context.Context, id string) (*model.Epic, error)
	CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error)
	UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error)
	DeleteEpic(ctx context.Context, id string) error
}

// EpicFilter specifies criteria for listing epics.
type EpicFilter struct {
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs []string `json:"-"`
	ProjectID  string   `json:"project_id,omitempty"`
	Status     string   `json:"status,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Offset     int      `json:"offset,omitempty"`
}

// JourneyStore defines CRUD operations for user journeys.
type JourneyStore interface {
	ListJourneys(ctx context.Context, filter JourneyFilter) ([]model.Journey, error)
	GetJourney(ctx context.Context, id string) (*model.Journey, error)
	CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error)
	UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error)
	DeleteJourney(ctx context.Context, id string) error
}

// JourneyFilter specifies criteria for listing journeys.
type JourneyFilter struct {
	ProjectID string `json:"project_id,omitempty"`
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs []string `json:"-"`
	EpicID     string   `json:"epic_id,omitempty"`
	Status     string   `json:"status,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Offset     int      `json:"offset,omitempty"`
}

// TaskStore defines CRUD operations for tasks.
type TaskStore interface {
	ListTasks(ctx context.Context, filter TaskFilter) ([]model.Task, error)
	// ListTasksForReleases returns all tasks whose release_id is in the given
	// set, in a single query path per concrete store (SQLite uses one chunked
	// `WHERE release_id IN (...)` IN clause; in-memory/fake stores iterate).
	// It collapses the O(N) per-release ListTasks fan-out used by the SDLC
	// queue frontier into O(1) DB round-trips (modulo SQLite's bound-variable
	// chunking). Duplicate IDs are de-duplicated; an empty slice returns no
	// tasks and no error. Result ordering is not guaranteed across releases —
	// callers that need a stable order must sort.
	ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error)
	// CountReleaseTasksByStatus counts the full release membership, returning
	// one entry per status present.
	CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error)
	GetTask(ctx context.Context, id string) (*model.Task, error)
	CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error)
	UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error)
	DeleteTask(ctx context.Context, id string) error
	BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error)
}

// TaskLifecycleUpdate is the lifecycle-only persistence patch consumed by
// stores that support service-owned status transitions.
type TaskLifecycleUpdate interface {
	Status() *model.TaskStatus
	ClaimedBy() *string
	ClaimedAt() **time.Time
	CompletedAt() **time.Time
	AssignedTo() *string
	ExpectedUpdatedAt() *time.Time
}

// HistoricalTaskStore inserts an interchange record without lifecycle history.
// A zero completion time denotes a missing timestamp in the source envelope.
type HistoricalTaskStore interface {
	CreateHistoricalTask(context.Context, model.CreateTask, time.Time) (*model.Task, error)
}

// TaskReleaseAdditionStore is available only inside the owning write transaction.
type TaskReleaseAdditionStore interface {
	RecordTaskReleaseAddition(context.Context, *model.Task, taskaudit.ReleaseAddition, taskaudit.ApprovalPair) error
	BatchChangesTaskRelease(context.Context, model.BatchTaskFilter, string) (bool, error)
}

// ReleaseLifecycleIntent carries private per-write release policy inputs.
type ReleaseLifecycleIntent struct {
	RunEntry    string
	ClaimedFrom model.TaskStatus // Set when this run acquired the task claim.
	Approval    taskaudit.ApprovalPair
	From        string
	To          string
}

// TaskLifecycleAudit accompanies a lifecycle patch without losing audit intent
// or the optional per-call output receipt. An empty reason is legal locally.
type TaskLifecycleAudit struct {
	WriteStatusHistory    bool
	ChangedBy             string
	ChangeReason          *string
	StatusHistoryRecorded *bool
	SkipDesignEntryCheck  bool // Carries the existing forced transition policy into storage.
	Release               ReleaseLifecycleIntent
	// RunCompletion is the completing dispatched run's identity, recorded on the
	// completion audit row. It is nil for interactive completion.
	RunCompletion *taskaudit.RunCompletion
}

// AuditedTaskLifecycleUpdate extends the patch without changing unaudited
// claim/update implementations. Every audit field travels with the write.
type AuditedTaskLifecycleUpdate interface {
	TaskLifecycleUpdate
	LifecycleAudit() TaskLifecycleAudit
}

// AuditedTaskLifecycleStore commits the lifecycle patch and status history in
// one transaction. A provider unable to do so must refuse before mutation.
type AuditedTaskLifecycleStore interface {
	UpdateTaskLifecycleWithAudit(context.Context, string, AuditedTaskLifecycleUpdate) (*model.Task, error)
}

// EscalationPauseStore commits an escalation pause ATOMICALLY with the task's
// queue-row terminal transition: the lifecycle patch, its status history, and
// marking the task's task_queue row terminal all happen in one transaction.
//
// The two-commit shape it replaces is the leaked-lease defect: a process that
// died between the escalation commit and the queue sweep left the row
// non-terminal, and once its lease expired the reclaim branch handed the same
// payload out again — re-running work a human already owns. A queue row that is
// absent is legal (ad-hoc and queue-only payloads have no row); the write is
// then just the ordinary audited lifecycle patch.
type EscalationPauseStore interface {
	PauseForEscalation(context.Context, string, AuditedTaskLifecycleUpdate, *PendingEscalation) (*model.Task, error)
}

// TaskLifecycleStore is the separate service-owned port for lifecycle task
// operations. Generic task data updates must not write lifecycle columns.
type TaskLifecycleStore interface {
	GetTask(ctx context.Context, id string) (*model.Task, error)
	ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error)
	UpdateTaskLifecycle(ctx context.Context, id string, p TaskLifecycleUpdate) (*model.Task, error)
	CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error)
	CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error)
	CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error)
	GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error)
	IncrementAgentTasksCompleted(ctx context.Context, name string) error
}

// TaskBulkLifecycleStore is the plugin mirror of host
// storage.TaskBulkLifecycleStore. See the host-side doc comment for the
// full contract; the two interfaces stay in sync per
// feedback_local_cloud_parity so the shared batchupdate runner sees the
// same bulk-capable shape on both code paths.
type TaskBulkLifecycleStore interface {
	BulkUpdateTaskLifecycle(ctx context.Context, patches []BulkTaskLifecyclePatch) (int, error)
}

// BatchStatusLogStore is an optional StatusLogStore extension that writes
// multiple status-transition audit entries atomically.
type BatchStatusLogStore interface {
	BatchCreateStatusTransitions(ctx context.Context, ps []model.CreateStatusTransition) error
}

// BulkTaskLifecyclePatch is the plugin mirror of host
// storage.BulkTaskLifecyclePatch. Identical field set and semantics —
// see the host doc.
type BulkTaskLifecyclePatch struct {
	TaskID            string
	NewStatus         model.TaskStatus
	ExpectedUpdatedAt time.Time
	EnteringCompleted bool
	LeavingCompleted  bool
	ReleaseID         *string
	Audit             TaskLifecycleAudit
}

// TaskLifecycleMalformedStore reports rows that predate lifecycle DB
// invariants or were written through an unauthorized storage bypass.
type TaskLifecycleMalformedStore interface {
	CountMalformedTaskLifecycleRows(ctx context.Context) (int, error)
}

// TaskFilter specifies criteria for listing tasks.
// TaskOrder selects the ordering of readable task rows.
type TaskOrder string

const (
	TaskOrderCreatedAt TaskOrder = "created_at"
	TaskOrderWSJF      TaskOrder = "wsjf"
)

type TaskFilter struct {
	OrderBy TaskOrder `json:"-"`
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs    []string         `json:"-"`
	ProjectID     string           `json:"project_id,omitempty"`
	EpicID        string           `json:"epic_id,omitempty"`
	JourneyID     string           `json:"journey_id,omitempty"`
	ReleaseID     string           `json:"release_id,omitempty"`
	Status        model.TaskStatus `json:"status,omitempty"`
	Priority      string           `json:"priority,omitempty"`
	AssignedTo    string           `json:"assigned_to,omitempty"`
	ClaimedBefore *time.Time       `json:"claimed_before,omitempty"`
	Limit         int              `json:"limit,omitempty"`
	Offset        int              `json:"offset,omitempty"`
}

// DesignStore defines CRUD operations for designs.
type DesignStore interface {
	ListDesigns(ctx context.Context, filter DesignFilter) ([]model.Design, error)
	GetDesign(ctx context.Context, id string) (*model.Design, error)
	GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error)
	CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error)
	UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error)
	DeleteDesign(ctx context.Context, id string) error
}

// DesignFilter specifies criteria for listing designs.
type DesignFilter struct {
	ProjectID string `json:"project_id,omitempty"`
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs []string `json:"-"`
	TaskID     string   `json:"task_id,omitempty"`
	Status     string   `json:"status,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Offset     int      `json:"offset,omitempty"`
}

// TaskDependencyStore defines operations for task dependency edges.
// Dependencies are immutable: they can be created, listed, and deleted,
// but never updated (no OCC needed).
type TaskDependencyStore interface {
	CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error)
	DeleteTaskDependency(ctx context.Context, id string) error
	ListTaskDependencies(ctx context.Context, filter TaskDependencyFilter) ([]model.TaskDependency, error)
	HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error)
}

// TaskDependencyFilter specifies criteria for listing task dependencies.
type TaskDependencyFilter struct {
	TaskID          string   `json:"task_id,omitempty"`
	TaskIDs         []string `json:"task_ids,omitempty"`
	DependsOnTaskID string   `json:"depends_on_task_id,omitempty"`
}

// ReleaseDependencyStore defines operations for release dependency edges.
// Dependencies are immutable: they can be created, listed, and deleted,
// but never updated (no OCC needed).
type ReleaseDependencyStore interface {
	CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error)
	DeleteReleaseDependency(ctx context.Context, id string) error
	ListReleaseDependencies(ctx context.Context, filter ReleaseDependencyFilter) ([]model.ReleaseDependency, error)
	HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error)
}

// ReleaseDependencyFilter specifies criteria for listing release dependencies.
type ReleaseDependencyFilter struct {
	ReleaseID          string `json:"release_id,omitempty"`
	DependsOnReleaseID string `json:"depends_on_release_id,omitempty"`
}

// ReviewResultStore defines operations for review result storage.
// Review results are immutable: they can be created, listed, and retrieved,
// but never updated or deleted.
//
// GetLatestReviewResult returns the single most-recent review for a
// given (release_id, review_type) pair — the release_shipped gate uses
// this to enforce release-scoped code-review evidence. Returns (nil, nil)
// when no review exists (so the gate can distinguish "absent" from
// "errored").
type ReviewResultStore interface {
	CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error)
	GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error)
	GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error)
	ListReviewResults(ctx context.Context, filter ReviewResultFilter) ([]model.ReviewResult, error)
}

// ReviewResultFilter specifies criteria for listing review results.
// ReleaseID was added to mirror the host's ReviewResultFilter shape so
// callers can scope review-result lookups by release-id alongside the
// existing task-id and review-type filters.
type ReviewResultFilter struct {
	TaskID     string `json:"task_id,omitempty"`
	ReleaseID  string `json:"release_id,omitempty"`
	ReviewType string `json:"review_type,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// StatusLogStore defines operations for task status transition audit log.
// Status transitions are immutable: they can be created and listed,
// but never updated or deleted.
type StatusLogStore interface {
	CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error)
	ListStatusTransitions(ctx context.Context, filter StatusLogFilter) ([]model.StatusTransition, error)
}

// TaskStatusHistoryReader includes approval-only events in public history.
type TaskStatusHistoryReader interface {
	ListTaskStatusHistory(context.Context, StatusLogFilter) ([]model.StatusTransition, error)
}

// StatusLogFilter specifies criteria for listing status transitions.
type StatusLogFilter struct {
	IncludeApprovalEvents bool   `json:"-"`
	TaskID                string `json:"task_id,omitempty"`
	Limit                 int    `json:"limit,omitempty"`
	Offset                int    `json:"offset,omitempty"`
	Descending            bool   `json:"descending,omitempty"`
}

// AgentStore defines operations for agent identity tracking.
// Agents are auto-created on first use -- no registration required.
type AgentStore interface {
	GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error)
	UpdateAgentLastSeen(ctx context.Context, name string) error
	IncrementAgentTasksCompleted(ctx context.Context, name string) error
	GetAgent(ctx context.Context, name string) (*model.Agent, error)
	GetAgentByID(ctx context.Context, id string) (*model.Agent, error)
	ListAgents(ctx context.Context) ([]model.Agent, error)
}

// TaskProgressStore defines operations for task progress tracking.
type TaskProgressStore interface {
	CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error)
	ListTaskProgress(ctx context.Context, filter TaskProgressFilter) ([]model.TaskProgress, error)
}

// TimedOutClaimStore defines optimized lookup for claimed tasks whose timeout
// has expired without any progress activity after the cutoff.
type TimedOutClaimStore interface {
	ListReclaimableClaimedTasks(ctx context.Context, cutoff time.Time) ([]model.Task, error)
}

// TaskProgressFilter specifies criteria for listing task progress entries.
type TaskProgressFilter struct {
	ProjectID   string    `json:"project_id,omitempty"`
	TaskID      string    `json:"task_id,omitempty"`
	TaskIDs     []string  `json:"task_ids,omitempty"`     // match any of these task IDs
	LoggedAfter time.Time `json:"logged_after,omitempty"` // only entries after this time
	Limit       int       `json:"limit,omitempty"`
	Offset      int       `json:"offset,omitempty"`
}

// WorkLogStore defines operations for work event logging.
type WorkLogStore interface {
	CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error)
	ListWorkLogs(ctx context.Context, filter WorkLogFilter) ([]model.WorkLog, error)
}

// WorkLogFilter specifies criteria for listing work log entries.
type WorkLogFilter struct {
	TaskID    string `json:"task_id,omitempty"`
	AgentName string `json:"agent_name,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Offset    int    `json:"offset,omitempty"`
}

// KnowledgeStore defines operations for knowledge graph relationships and history.
type KnowledgeStore interface {
	CreateRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error)
	ListRelationships(ctx context.Context, filter KnowledgeRelFilter) ([]model.KnowledgeRelationship, error)
	SearchKnowledge(ctx context.Context, query string, filter DecisionFilter) (*model.SearchResult, error)
	GetKnowledgeContext(ctx context.Context, entityID, entityType string) (*model.ContextResult, error)
	ListDecisionHistory(ctx context.Context, filter HistoryFilter) ([]model.HistoryEntry, error)
}

// KnowledgeRelFilter specifies criteria for listing knowledge relationships.
type KnowledgeRelFilter struct {
	SourceID     string `json:"source_id,omitempty"`
	TargetID     string `json:"target_id,omitempty"`
	RelationType string `json:"relation_type,omitempty"`
	Limit        int    `json:"limit,omitempty"`
	Offset       int    `json:"offset,omitempty"`
}

// WorkSessionStore defines CRUD operations for work sessions. A work session
// records that an agent began working on one or more target work-items against
// a workspace baseline.
type WorkSessionStore interface {
	BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error)
	EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error)
	GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error)
	ListWorkSessions(ctx context.Context, filter WorkSessionFilter) ([]model.WorkSession, error)
}

// WorkSessionFilter specifies criteria for listing work sessions. All fields
// are optional; the empty filter returns the most recent sessions across all
// agents and targets (subject to Limit).
type WorkSessionFilter struct {
	AgentID   string                  `json:"agent_id,omitempty"`
	TaskID    string                  `json:"task_id,omitempty"`
	ReleaseID string                  `json:"release_id,omitempty"`
	RepoRoot  string                  `json:"repo_root,omitempty"`
	Status    model.WorkSessionStatus `json:"status,omitempty"`
	Limit     int                     `json:"limit,omitempty"`
	Offset    int                     `json:"offset,omitempty"`
}

// DecisionStore defines operations for decisions.
type DecisionStore interface {
	ListDecisions(ctx context.Context, filter DecisionFilter) ([]model.Decision, error)
	GetDecision(ctx context.Context, id string) (*model.Decision, error)
	CreateDecision(ctx context.Context, p model.CreateDecision) (*model.Decision, error)
	SearchDecisions(ctx context.Context, filter DecisionSearchFilter) ([]model.Decision, error)
}

// DecisionSupersessionStore is the deliberately narrow write surface for the
// append-oriented knowledge base. It atomically retains and retires the target
// decision while creating the decision-to-decision supersedes relationship;
// it is not a general decision update API.
type DecisionSupersessionStore interface {
	SupersedeDecision(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error)
}

// DecisionSearchFilter specifies criteria for searching decisions by keyword.
// Limit/Offset bound the page; a limit of zero means "no LIMIT" (the handler is
// the clamp boundary), and an offset without a limit still applies.
type DecisionSearchFilter struct {
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs []string `json:"-"`
	Query      string   `json:"query"`
	ProjectID  string   `json:"project_id,omitempty"`
	Limit      int      `json:"limit,omitempty"`
	Offset     int      `json:"offset,omitempty"`
}

// HistoryFilter specifies criteria for listing a decision's history entries.
type HistoryFilter struct {
	DecisionID string `json:"decision_id"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// DecisionFilter specifies criteria for listing decisions.
type DecisionFilter struct {
	// DesignReview applies the local policy for decision evidence and requires
	// an available corpus. It is internal to the review service.
	DesignReview bool `json:"-"`
	// ProjectIDs is an internal resolved set: nil is unrestricted, empty matches nothing.
	ProjectIDs   []string `json:"-"`
	ProjectID    string   `json:"project_id,omitempty"`
	DecisionType string   `json:"decision_type,omitempty"`
	Status       string   `json:"status,omitempty"`
	Limit        int      `json:"limit,omitempty"`
	Offset       int      `json:"offset,omitempty"`
}
