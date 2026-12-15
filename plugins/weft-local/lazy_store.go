package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/clearanceport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// lazyStore is a storage.Store that defers opening (and migrating) the
// underlying SQLite database until the first storage operation.
//
// The weft-local subprocess boots for any retained runtime component. If a
// higher-precedence provider takes storage, daemon and patterns, weft-local
// may still retain gates and the Git protocol. Git-only ownership keeps the
// transport active without admitting its bundle tools. Losing the Git
// component as well as the other bindings leaves weft-local unbooted.
//
// Opening the SQLite store eagerly at process start (the old behavior) meant a
// foreign/incompatible local .weft/sdlc.db crashed the handshake and spewed an
// error-level boot line on every command, even though storage ownership routed
// elsewhere.
//
// By deferring sqlite.New to first use:
//   - when storage is owned elsewhere, no storage call routes to weft-local, so
//     the DB stays unopened by boot and by Git protocol calls; and
//   - when weft-local owns storage, the first storage call opens the store and
//     surfaces a clear IncompatibleDatabaseError (from
//     sqlite.verifyWeftLocalLineage) at that point instead of a raw SQLite
//     error at boot.
//
// Opening, migration orchestration and the retry/fatal/terminal-close rationale
// live in storeinit.OpenSQLite and storeinit.LazyHandle, shared with embedded storage.
//
// The full storage.Store surface is implemented (not a subset) because service
// constructors type-assert the store against optional sub-interfaces (e.g.
// storage.TaskLifecycleStore); a partial proxy would silently disable those
// capabilities.
type lazyStore struct {
	workflowRoot      atomic.Pointer[string]
	handle            *storeinit.LazyHandle
	dbPath            string
	projectRoot       string
	absentReadRefusal string
}

// Compile-time check that lazyStore implements the full storage.Store surface.
var _ storage.Store = (*lazyStore)(nil)
var _ storage.ReleaseReviewStore = (*lazyStore)(nil)
var _ storage.DispatchWorkSessionStore = (*lazyStore)(nil)
var _ storage.EscalationPauseStore = (*lazyStore)(nil)
var _ clearanceport.Store = (*lazyStore)(nil)

// newLazyStore constructs a lazy store proxy. No database file is touched until
// the first storage operation.
func newLazyStore(dbPath, projectRoot string, exportEnabled bool) *lazyStore {
	store := &lazyStore{dbPath: dbPath, projectRoot: projectRoot}
	store.handle = storeinit.NewLazyHandleContext(func(ctx context.Context) (storage.Store, error) {
		return storeinit.GuardSelectedStoreOpen(ctx, dbPath, projectRoot, func(path string, options ...sqlite.OpenOption) (storage.Store, error) {
			return storeinit.OpenSQLiteContext(ctx, path, projectRoot, exportEnabled, options...)
		})
	}, nil)
	store.SetWorkflowProjectRoot(projectRoot)
	return store
}

// WorkflowProjectRoot is available without opening the lazy database.
func (l *lazyStore) WorkflowProjectRoot() string {
	if root := l.workflowRoot.Load(); root != nil {
		return *root
	}
	return ""
}
func (l *lazyStore) SetWorkflowProjectRoot(root string) { l.workflowRoot.Store(&root) }

// resolve delegates opening, migration and latching to storeinit.LazyHandle.
func (l *lazyStore) resolve() (storage.Store, error) {
	return l.resolveContext(context.Background())
}

func (l *lazyStore) resolveContext(ctx context.Context) (storage.Store, error) {
	store, err := l.handle.ResolveContext(ctx)
	if rooted, ok := store.(interface{ SetWorkflowProjectRoot(string) }); ok {
		rooted.SetWorkflowProjectRoot(l.WorkflowProjectRoot())
	}
	return store, err
}

func (l *lazyStore) resolveWrite(ctx context.Context) (storage.Store, error) {
	return l.resolveContext(storeinit.WithStoreMutation(ctx))
}

func (l *lazyStore) resolveRead(ctx context.Context) (storage.Store, error) {
	s, err := l.handle.ResolveRead(ctx, l.dbPath, storeinit.AbsentReadPolicy{ProjectRoot: l.projectRoot, RefusalMessage: l.absentReadRefusal})
	var refusal *storeinit.AbsentReadRefusal
	if errors.As(err, &refusal) {
		return nil, &storeReadRefusedError{
			ProtocolError: &ProtocolError{Code: "STORE_READ_REFUSED", Message: refusal.Message},
			refusal:       refusal,
		}
	}
	if rooted, ok := s.(interface{ SetWorkflowProjectRoot(string) }); ok {
		rooted.SetWorkflowProjectRoot(l.WorkflowProjectRoot())
	}
	return s, err
}

// storeReadRefusedError keeps the absence available to the in-process outbox
// reader while exposing the protocol error to ordinary read callers.
type storeReadRefusedError struct {
	*ProtocolError
	refusal *storeinit.AbsentReadRefusal
}

func (e *storeReadRefusedError) Unwrap() []error {
	return []error{e.ProtocolError, e.refusal}
}

var errStoreClosed = storeinit.ErrClosed

// DB returns the underlying *sql.DB handle, opening the store on demand.
// Returns nil if the store could not be opened or does not expose a handle.
// Prefer SQLiteDB when an error is needed.
func (l *lazyStore) DB() *sql.DB {
	db, err := l.SQLiteDB()
	if err != nil {
		return nil
	}
	return db
}

// SQLiteDB returns the underlying *sql.DB handle, opening the lazy store on
// demand and surfacing the open error (e.g. the clear IncompatibleDatabaseError)
// when the store cannot be opened.
func (l *lazyStore) SQLiteDB() (*sql.DB, error) {
	return l.SQLiteDBContext(context.Background())
}

// SQLiteDBContext opens the same lazy store and exposes the same handle.
// The request supplies opener metadata. The caller applies its cancellation
// to SQL operations on the shared handle.
func (l *lazyStore) SQLiteDBContext(ctx context.Context) (*sql.DB, error) {
	s, err := l.resolveContext(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	dbStore, ok := s.(interface{ DB() *sql.DB })
	if !ok {
		return nil, fmt.Errorf("lazy store does not expose a SQLite database handle")
	}
	return dbStore.DB(), nil
}

// Close delegates terminal shutdown to the shared lifecycle owner.
func (l *lazyStore) Close() error {
	return l.handle.Close()
}

// WithReadTx resolves the store then delegates the read-only transaction.
func (l *lazyStore) WithReadTx(ctx context.Context, fn func(storage.Store) error) error {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return err
	}
	return storage.ReadTx(ctx, s, fn)
}

// WithOptimisticTx resolves the store then delegates the optimistic transaction.
func (l *lazyStore) WithOptimisticTx(ctx context.Context, fn func(storage.Store) error) error {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	return storage.OptimisticTx(ctx, s, fn)
}

// WithTx resolves the store then delegates the transaction.
func (l *lazyStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	s, err := l.resolveContext(ctx)
	if err != nil {
		return err
	}
	return s.WithTx(ctx, fn)
}

// EnsureDefaultBacklog resolves the store then delegates. EnsureDefaultBacklog
// is an optional local-SQL capability (not part of storage.Store), so the
// resolved store is type-asserted; the concrete SQLite store implements it.
func (l *lazyStore) EnsureDefaultBacklog(ctx context.Context, projectID string) (storage.DefaultBacklogResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return storage.DefaultBacklogResult{}, err
	}
	ensurer, ok := s.(storage.DefaultBacklogEnsurer)
	if !ok {
		return storage.DefaultBacklogResult{}, fmt.Errorf("underlying store does not support default-backlog resolution")
	}
	return ensurer.EnsureDefaultBacklog(ctx, projectID)
}

// --- ProjectStore ---

func (l *lazyStore) ListProjects(ctx context.Context, filter storage.ProjectFilter) ([]model.Project, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListProjects(ctx, filter)
}

func (l *lazyStore) GetProject(ctx context.Context, id string) (*model.Project, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetProject(ctx, id)
}

func (l *lazyStore) CreateProject(ctx context.Context, p model.CreateProject) (*model.Project, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateProject(ctx, p)
}

func (l *lazyStore) UpdateProject(ctx context.Context, id string, p model.UpdateProject) (*model.Project, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateProject(ctx, id, p)
}

func (l *lazyStore) DeleteProject(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteProject(ctx, id)
}

// --- ReleaseStore ---

func (l *lazyStore) ListReleases(ctx context.Context, filter storage.ReleaseFilter) ([]model.Release, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListReleases(ctx, filter)
}

func (l *lazyStore) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetRelease(ctx, id)
}

func (l *lazyStore) CreateRelease(ctx context.Context, p model.CreateRelease) (*model.Release, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateRelease(ctx, p)
}

func (l *lazyStore) UpdateRelease(ctx context.Context, id string, p model.UpdateRelease) (*model.Release, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateRelease(ctx, id, p)
}

func (l *lazyStore) DeleteRelease(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteRelease(ctx, id)
}

// --- EpicStore ---

func (l *lazyStore) ListEpics(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListEpics(ctx, filter)
}

func (l *lazyStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetEpic(ctx, id)
}

func (l *lazyStore) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateEpic(ctx, p)
}

func (l *lazyStore) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateEpic(ctx, id, p)
}

func (l *lazyStore) DeleteEpic(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteEpic(ctx, id)
}

// --- JourneyStore ---

func (l *lazyStore) ListJourneys(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListJourneys(ctx, filter)
}

func (l *lazyStore) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetJourney(ctx, id)
}

func (l *lazyStore) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateJourney(ctx, p)
}

func (l *lazyStore) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateJourney(ctx, id, p)
}

func (l *lazyStore) DeleteJourney(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteJourney(ctx, id)
}

// --- TaskStore ---

func (l *lazyStore) ListTasks(ctx context.Context, filter storage.TaskFilter) ([]model.Task, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListTasks(ctx, filter)
}

func (l *lazyStore) ListTasksForReleases(ctx context.Context, releaseIDs []string) ([]model.Task, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListTasksForReleases(ctx, releaseIDs)
}

func (l *lazyStore) CountReleaseTasksByStatus(ctx context.Context, releaseID string) (map[model.TaskStatus]int, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.CountReleaseTasksByStatus(ctx, releaseID)
}

func (l *lazyStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetTask(ctx, id)
}

func (l *lazyStore) CreateTask(ctx context.Context, p model.CreateTask) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateTask(ctx, p)
}

func (l *lazyStore) UpdateTask(ctx context.Context, id string, p model.UpdateTaskData) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateTask(ctx, id, p)
}

func (l *lazyStore) DeleteTask(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteTask(ctx, id)
}

func (l *lazyStore) BatchUpdateTasks(ctx context.Context, filter model.BatchTaskFilter, update model.BatchTaskUpdate) (int, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return 0, err
	}
	return s.BatchUpdateTasks(ctx, filter, update)
}

// --- TaskLifecycleStore (GetTask shared with TaskStore above) ---

func (l *lazyStore) ClaimTaskLifecycle(ctx context.Context, taskID string, agentID string, expectedUpdatedAt *time.Time) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.ClaimTaskLifecycle(ctx, taskID, agentID, expectedUpdatedAt)
}

func (l *lazyStore) UpdateTaskLifecycle(ctx context.Context, id string, p storage.TaskLifecycleUpdate) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateTaskLifecycle(ctx, id, p)
}

func (l *lazyStore) UpdateTaskLifecycleWithAudit(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	audited, ok := s.(storage.AuditedTaskLifecycleStore)
	if !ok {
		return nil, fmt.Errorf("resolved store does not support atomic lifecycle history: %w", model.ErrInvalid)
	}
	return audited.UpdateTaskLifecycleWithAudit(ctx, id, p)
}

// PauseForEscalation resolves the store then delegates the atomic pause. The
// resolved store must serve the port; a store that cannot is refused rather
// than silently demoted to two commits, because two commits is the leaked-lease
// defect this port exists to close.
func (l *lazyStore) PauseForEscalation(ctx context.Context, id string, p storage.AuditedTaskLifecycleUpdate, pending *storage.PendingEscalation) (*model.Task, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	pauser, ok := s.(storage.EscalationPauseStore)
	if !ok {
		return nil, fmt.Errorf("resolved store does not support atomic escalation pause: %w", model.ErrInvalid)
	}
	return pauser.PauseForEscalation(ctx, id, p, pending)
}

// --- DesignStore ---

func (l *lazyStore) ListDesigns(ctx context.Context, filter storage.DesignFilter) ([]model.Design, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListDesigns(ctx, filter)
}

func (l *lazyStore) GetDesign(ctx context.Context, id string) (*model.Design, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetDesign(ctx, id)
}

func (l *lazyStore) GetDesignByTaskID(ctx context.Context, taskID string) (*model.Design, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetDesignByTaskID(ctx, taskID)
}

func (l *lazyStore) CreateDesign(ctx context.Context, p model.CreateDesign) (*model.Design, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateDesign(ctx, p)
}

func (l *lazyStore) UpdateDesign(ctx context.Context, id string, p model.UpdateDesign) (*model.Design, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.UpdateDesign(ctx, id, p)
}

func (l *lazyStore) DeleteDesign(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteDesign(ctx, id)
}

// --- TaskDependencyStore ---

func (l *lazyStore) CreateTaskDependency(ctx context.Context, p model.CreateTaskDependency) (*model.TaskDependency, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateTaskDependency(ctx, p)
}

func (l *lazyStore) DeleteTaskDependency(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteTaskDependency(ctx, id)
}

func (l *lazyStore) ListTaskDependencies(ctx context.Context, filter storage.TaskDependencyFilter) ([]model.TaskDependency, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListTaskDependencies(ctx, filter)
}

func (l *lazyStore) HasTaskDependencyCycle(ctx context.Context, taskID, dependsOnTaskID string) (bool, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return false, err
	}
	return s.HasTaskDependencyCycle(ctx, taskID, dependsOnTaskID)
}

// --- ReleaseDependencyStore ---

func (l *lazyStore) CreateReleaseDependency(ctx context.Context, p model.CreateReleaseDependency) (*model.ReleaseDependency, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateReleaseDependency(ctx, p)
}

func (l *lazyStore) DeleteReleaseDependency(ctx context.Context, id string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.DeleteReleaseDependency(ctx, id)
}

func (l *lazyStore) ListReleaseDependencies(ctx context.Context, filter storage.ReleaseDependencyFilter) ([]model.ReleaseDependency, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListReleaseDependencies(ctx, filter)
}

func (l *lazyStore) HasReleaseDependencyCycle(ctx context.Context, releaseID, dependsOnReleaseID string) (bool, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return false, err
	}
	return s.HasReleaseDependencyCycle(ctx, releaseID, dependsOnReleaseID)
}

// --- ReviewResultStore ---

func (l *lazyStore) CreateReviewResult(ctx context.Context, p model.CreateReviewResult) (*model.ReviewResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateReviewResult(ctx, p)
}

func (l *lazyStore) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetReviewResult(ctx, id)
}

func (l *lazyStore) GetLatestReviewResult(ctx context.Context, releaseID, reviewType string) (*model.ReviewResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetLatestReviewResult(ctx, releaseID, reviewType)
}

func (l *lazyStore) ListReviewResults(ctx context.Context, filter storage.ReviewResultFilter) ([]model.ReviewResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListReviewResults(ctx, filter)
}

// --- ReleaseReviewStore ---

func releaseReviewPort(s storage.Store) (storage.ReleaseReviewStore, error) {
	port, ok := s.(storage.ReleaseReviewStore)
	if !ok {
		return nil, errors.New("release review attempts are unavailable on this store")
	}
	return port, nil
}

func (l *lazyStore) AdmitReleaseReviewAttempt(ctx context.Context, p model.AdmitReleaseReviewAttempt) (*model.ReleaseReviewAttempt, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.AdmitReleaseReviewAttempt(ctx, p)
}

func (l *lazyStore) BindReleaseReviewAttemptScope(ctx context.Context, attemptID string, requestJSON []byte, requestSHA256 string) (*model.ReleaseReviewAttempt, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.BindReleaseReviewAttemptScope(ctx, attemptID, requestJSON, requestSHA256)
}

func (l *lazyStore) FinalizeReleaseReviewAttempt(ctx context.Context, p model.FinalizeReleaseReviewAttempt) (*model.ReviewResult, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.FinalizeReleaseReviewAttempt(ctx, p)
}

func (l *lazyStore) LatestReleaseReviewAttempt(ctx context.Context, releaseID, slot string) (*model.ReleaseReviewAttempt, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.LatestReleaseReviewAttempt(ctx, releaseID, slot)
}

func (l *lazyStore) FindCompletedReleaseReviewResult(ctx context.Context, releaseID, slot, inputDigest string) (*model.ReviewResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.FindCompletedReleaseReviewResult(ctx, releaseID, slot, inputDigest)
}

func (l *lazyStore) AcquireReleaseProducerLock(ctx context.Context, releaseID string) (func(), error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	port, err := releaseReviewPort(s)
	if err != nil {
		return nil, err
	}
	return port.AcquireReleaseProducerLock(ctx, releaseID)
}

// --- StatusLogStore (CreateStatusTransition shared with TaskLifecycleStore) ---

func (l *lazyStore) CreateStatusTransition(ctx context.Context, p model.CreateStatusTransition) (*model.StatusTransition, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateStatusTransition(ctx, p)
}

func (l *lazyStore) ListStatusTransitions(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListStatusTransitions(ctx, filter)
}

func (l *lazyStore) ListTaskStatusHistory(ctx context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	if reader, ok := s.(storage.TaskStatusHistoryReader); ok {
		return reader.ListTaskStatusHistory(ctx, filter)
	}
	return s.ListStatusTransitions(ctx, filter)
}

// --- AgentStore (GetOrCreateAgent + IncrementAgentTasksCompleted shared with TaskLifecycleStore) ---

func (l *lazyStore) GetOrCreateAgent(ctx context.Context, name string) (*model.Agent, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetOrCreateAgent(ctx, name)
}

func (l *lazyStore) UpdateAgentLastSeen(ctx context.Context, name string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.UpdateAgentLastSeen(ctx, name)
}

func (l *lazyStore) IncrementAgentTasksCompleted(ctx context.Context, name string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	return s.IncrementAgentTasksCompleted(ctx, name)
}

func (l *lazyStore) GetAgent(ctx context.Context, name string) (*model.Agent, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetAgent(ctx, name)
}

func (l *lazyStore) GetAgentByID(ctx context.Context, id string) (*model.Agent, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetAgentByID(ctx, id)
}

func (l *lazyStore) ListAgents(ctx context.Context) ([]model.Agent, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListAgents(ctx)
}

// --- TaskProgressStore (CreateTaskProgress shared with TaskLifecycleStore) ---

func (l *lazyStore) CreateTaskProgress(ctx context.Context, p model.CreateTaskProgress) (*model.TaskProgress, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateTaskProgress(ctx, p)
}

func (l *lazyStore) ListTaskProgress(ctx context.Context, filter storage.TaskProgressFilter) ([]model.TaskProgress, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListTaskProgress(ctx, filter)
}

// --- WorkLogStore (CreateWorkLog shared with TaskLifecycleStore) ---

func (l *lazyStore) CreateWorkLog(ctx context.Context, p model.CreateWorkLog) (*model.WorkLog, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateWorkLog(ctx, p)
}

func (l *lazyStore) ListWorkLogs(ctx context.Context, filter storage.WorkLogFilter) ([]model.WorkLog, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListWorkLogs(ctx, filter)
}

// --- DecisionStore ---

func (l *lazyStore) ListDecisions(ctx context.Context, filter storage.DecisionFilter) ([]model.Decision, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListDecisions(ctx, filter)
}

func (l *lazyStore) GetDecision(ctx context.Context, id string) (*model.Decision, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetDecision(ctx, id)
}

func (l *lazyStore) CreateDecision(ctx context.Context, p model.CreateDecision) (*model.Decision, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateDecision(ctx, p)
}

func (l *lazyStore) SearchDecisions(ctx context.Context, filter storage.DecisionSearchFilter) ([]model.Decision, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.SearchDecisions(ctx, filter)
}

func (l *lazyStore) SupersedeDecision(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.SupersedeDecision(ctx, p)
}

// --- KnowledgeStore ---

func (l *lazyStore) CreateRelationship(ctx context.Context, p model.CreateRelationship) (*model.KnowledgeRelationship, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.CreateRelationship(ctx, p)
}

func (l *lazyStore) ListRelationships(ctx context.Context, filter storage.KnowledgeRelFilter) ([]model.KnowledgeRelationship, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListRelationships(ctx, filter)
}

func (l *lazyStore) SearchKnowledge(ctx context.Context, query string, filter storage.DecisionFilter) (*model.SearchResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.SearchKnowledge(ctx, query, filter)
}

func (l *lazyStore) GetKnowledgeContext(ctx context.Context, entityID, entityType string) (*model.ContextResult, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetKnowledgeContext(ctx, entityID, entityType)
}

func (l *lazyStore) ListDecisionHistory(ctx context.Context, filter storage.HistoryFilter) ([]model.HistoryEntry, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListDecisionHistory(ctx, filter)
}

// --- WorkSessionStore ---

func (l *lazyStore) BeginWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.BeginWorkSession(ctx, p)
}

func (l *lazyStore) EndWorkSession(ctx context.Context, id string, p model.EndWorkSession) (*model.WorkSession, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, err
	}
	return s.EndWorkSession(ctx, id, p)
}

func (l *lazyStore) GetWorkSession(ctx context.Context, id string) (*model.WorkSession, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetWorkSession(ctx, id)
}

func (l *lazyStore) ListWorkSessions(ctx context.Context, filter storage.WorkSessionFilter) ([]model.WorkSession, error) {
	s, err := l.resolveRead(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListWorkSessions(ctx, filter)
}

func (l *lazyStore) BeginDispatchWorkSession(ctx context.Context, p model.BeginWorkSession) (*model.WorkSession, bool, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return nil, false, err
	}
	port, ok := s.(storage.DispatchWorkSessionStore)
	if !ok {
		return nil, false, &storage.UnsupportedCapabilityError{Capability: "dispatch_work_session"}
	}
	return port.BeginDispatchWorkSession(ctx, p)
}

// --- WorktreeClearanceStore ---

func (l *lazyStore) BeginWorktreeClearance(ctx context.Context, req sqlite.WorktreeClearanceRequest) (bool, string, time.Time, error) {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return false, "", time.Time{}, err
	}
	port, ok := s.(clearanceport.Store)
	if !ok {
		return false, "", time.Time{}, &storage.UnsupportedCapabilityError{Capability: "worktree_clearance"}
	}
	return port.BeginWorktreeClearance(ctx, req)
}

func (l *lazyStore) EndWorktreeClearance(ctx context.Context, holdID, owner string) error {
	s, err := l.resolveWrite(ctx)
	if err != nil {
		return err
	}
	port, ok := s.(clearanceport.Store)
	if !ok {
		return &storage.UnsupportedCapabilityError{Capability: "worktree_clearance"}
	}
	return port.EndWorktreeClearance(ctx, holdID, owner)
}
