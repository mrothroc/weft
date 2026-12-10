// Package servicetest is a host-visible construction seam for weft-local
// services, used ONLY by host-package tests (internal/mcp, internal/cli,
// internal/app, test/e2e, test/integration).
//
// Go's internal/ visibility rules prevent those host packages from importing
// plugins/weft-local/internal/service directly, yet a large body of host
// behaviour tests must construct real weft-local service objects as fixtures
// to exercise host tool/daemon/CLI behaviour end-to-end. This package exposes
// exactly the service constructors, options, and value types those tests need
// — and nothing else.
//
// It is NOT a production facade: production plugin code imports
// plugins/weft-local/internal/service directly. The former services mega-facade
// (which mixed storage aliases, review-cache helpers, an orchestrator adapter,
// and status passthroughs into one god-file dual-imported by production code)
// was deleted in the architecture-debt contraction; this package preserves only
// the load-bearing test-fixture construction surface.
package servicetest

import (
	"context"
	"database/sql"

	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/sqlitestore"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// Service value types (aliases to the internal service implementations).
type (
	ProjectService           = pluginservice.ProjectService
	ReleaseService           = pluginservice.ReleaseService
	EpicService              = pluginservice.EpicService
	JourneyService           = pluginservice.JourneyService
	TaskService              = pluginservice.TaskService
	TaskTransitionCommand    = pluginservice.TaskTransitionCommand
	TaskClearClaimCommand    = pluginservice.TaskClearClaimCommand
	WorkSessionService       = pluginservice.WorkSessionService
	DesignService            = pluginservice.DesignService
	DesignServiceOption      = pluginservice.DesignServiceOption
	TaskLifecyclePort        = pluginservice.TaskLifecyclePort
	TaskDependencyService    = pluginservice.TaskDependencyService
	ReleaseDependencyService = pluginservice.ReleaseDependencyService
	ReviewResultService      = pluginservice.ReviewResultService
	// Host integration tests use servicetest as their single doorway to
	// plugin storage types needed for fixture assertions.
	WorkSessionFilter = storage.WorkSessionFilter
	SQLiteStore       = sqlitestore.SQLiteStore
	SQLiteTaskLeaser  = sqlitestore.SQLiteTaskLeaser
)

// Service constructors. Store parameters use the public storage facade types,
// which are exact aliases of the internal storage interfaces the underlying
// constructors expect.
func NewProjectService(store storage.ProjectStore) *ProjectService {
	return pluginservice.NewProjectService(store)
}

func NewReleaseService(store storage.ReleaseStore) *ReleaseService {
	return pluginservice.NewReleaseService(store)
}

func NewEpicService(store storage.EpicStore) *EpicService {
	return pluginservice.NewEpicService(store)
}

func NewJourneyService(store storage.JourneyStore) *JourneyService {
	return pluginservice.NewJourneyService(store)
}

func NewTaskService(store storage.Store, opts ...pluginservice.TaskServiceOption) *TaskService {
	return pluginservice.NewTaskService(pluginservice.DepsFromFullStore(store), opts...)
}

func NewWorkSessionService(store storage.WorkSessionStore) *WorkSessionService {
	return pluginservice.NewWorkSessionService(store)
}

func NewDesignService(store storage.DesignStore, opts ...DesignServiceOption) *DesignService {
	return pluginservice.NewDesignService(store, opts...)
}

func NewTaskDependencyService(store storage.TaskDependencyStore) *TaskDependencyService {
	return pluginservice.NewTaskDependencyService(store)
}

func NewReleaseDependencyService(store storage.ReleaseDependencyStore) *ReleaseDependencyService {
	return pluginservice.NewReleaseDependencyService(store)
}

func NewReviewResultService(store storage.ReviewResultStore, opts ...pluginservice.ReviewResultOption) *ReviewResultService {
	return pluginservice.NewReviewResultService(store, opts...)
}

// NewSQLiteStore initializes the selected database for a service test fixture.
func NewSQLiteStore(dbPath, projectRoot string, exportEnabled bool) (*SQLiteStore, error) {
	return sqlitestore.NewForWrite(context.Background(), dbPath, projectRoot, exportEnabled)
}

func NewSQLiteTaskLeaser(db *sql.DB, workerID string, engines []string) *SQLiteTaskLeaser {
	return sqlitestore.NewSQLiteTaskLeaser(db, workerID, engines)
}

// Construction options (passthrough vars preserve identity with the underlying
// service options).
var (
	WithProjectStore       = pluginservice.WithProjectStore
	WithPrerequisitePolicy = pluginservice.WithPrerequisitePolicy

	WithTaskStore         = pluginservice.WithTaskStore
	WithTaskLifecyclePort = pluginservice.WithTaskLifecyclePort
	WithStatusLogStore    = pluginservice.WithStatusLogStore
	WithReviewResultStore = pluginservice.WithReviewResultStore
	WithDesignStore       = pluginservice.WithDesignStore
	WithReleaseStore      = pluginservice.WithReleaseStore
)
