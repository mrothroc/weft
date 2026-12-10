package entityservice

import (
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// Services bundles the typed weft-local service handles that the per-kind
// adapters depend on. Construct via Services{...} and pass to NewProvider.
//
// Nil-valued services disable the corresponding adapter: callers that
// dispatch a Kind whose service is nil will receive apperrors.ErrInvalid
// ("unknown kind ...") because no adapter is registered for that Kind.
// This matches the entity.Provider contract for unknown kinds.
//
// Coverage is split into three groups (delivered incrementally to keep
// each change reviewable):
//
//   - Core SDLC: Projects, Epics, Journeys, Releases, Tasks.
//   - Audit/Result: Designs, ReviewResults, Decisions.
//   - Relational: TaskDependencies, ReleaseDependencies, StatusLog.
//
// Fields from all groups are present in this struct, but only the groups
// that have been wired in NewProvider are active. This keeps the Services
// type stable as additional groups are enabled.
type Services struct {
	// Core SDLC.
	Projects *service.ProjectService
	Epics    *service.EpicService
	Journeys *service.JourneyService
	Releases *service.ReleaseService
	Tasks    *service.TaskService

	// Audit/Result.
	Designs       *service.DesignService
	ReviewResults *service.ReviewResultService
	Decisions     *service.DecisionService

	// Relational.
	TaskDependencies    *service.TaskDependencyService
	ReleaseDependencies *service.ReleaseDependencyService
	// StatusLogReader reads from TaskService.ListStatusTransitions; the
	// status_log Kind reuses the TaskService handle rather than introducing
	// a separate read-only service.
	StatusLogReader *service.TaskService
}

// NewProvider constructs a Provider with adapters for every non-nil
// service in svcs.
//
// The returned Provider satisfies entity.Provider and is safe to register
// in a core/registry.DomainRegistry.
//
// Adapter registration is additive: if a service is nil, the Provider
// simply does not advertise the corresponding Kind. Capabilities for
// unregistered kinds return the zero value.
func NewProvider(svcs Services) *Provider {
	p := &Provider{adapters: map[entity.Kind]*kindAdapter{}}
	// Core SDLC.
	if svcs.Projects != nil {
		p.adapters[KindProject] = newProjectsAdapter(svcs.Projects)
	}
	if svcs.Epics != nil {
		p.adapters[KindEpic] = newEpicsAdapter(svcs.Epics)
	}
	if svcs.Journeys != nil {
		p.adapters[KindJourney] = newJourneysAdapter(svcs.Journeys)
	}
	if svcs.Releases != nil {
		p.adapters[KindRelease] = newReleasesAdapter(svcs.Releases)
	}
	if svcs.Tasks != nil {
		p.adapters[KindTask] = newTasksAdapter(svcs.Tasks)
	}
	// Audit/Result.
	if svcs.Designs != nil {
		p.adapters[KindDesign] = newDesignsAdapter(svcs.Designs, svcs.Tasks)
	}
	if svcs.ReviewResults != nil {
		p.adapters[KindReviewResult] = newReviewResultsAdapter(svcs.ReviewResults)
	}
	if svcs.Decisions != nil {
		p.adapters[KindDecision] = newDecisionsAdapter(svcs.Decisions)
	}
	// Relational.
	if svcs.TaskDependencies != nil {
		p.adapters[KindTaskDependency] = newTaskDependenciesAdapter(svcs.TaskDependencies)
	}
	if svcs.ReleaseDependencies != nil {
		p.adapters[KindReleaseDependency] = newReleaseDependenciesAdapter(svcs.ReleaseDependencies)
	}
	if svcs.StatusLogReader != nil {
		p.adapters[KindStatusLog] = newStatusLogAdapter(svcs.StatusLogReader)
	}
	p.build()
	return p
}
