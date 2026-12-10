package entityservice

import (
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// NewProviderFromStore constructs the weft-local entity provider over plugin
// storage interfaces. It takes the full plugin store (storage.Store) because it
// wires every store-backed entity service (projects, releases, epics, journeys,
// tasks, designs, review results, decisions, and both dependency graphs).
func NewProviderFromStore(store storage.Store) *Provider {
	if store == nil {
		return NewProvider(Services{})
	}
	var taskSvc *pluginservice.TaskService
	projectRoot := ""
	if rooted, ok := store.(interface{ WorkflowProjectRoot() string }); ok {
		projectRoot = rooted.WorkflowProjectRoot()
		taskSvc = runtimeinit.NewDaemonTaskService(store, projectRoot)
	} else {
		taskSvc = pluginservice.NewTaskService(pluginservice.DepsFromFullStore(store))
	}
	designSvc := pluginservice.NewDesignService(store,
		pluginservice.WithReviewResultStore(store),
		pluginservice.WithTaskLifecyclePort(taskSvc),
		pluginservice.WithTaskLifecyclePortFactory(func(tx storage.Store) pluginservice.TaskLifecyclePort {
			return runtimeinit.NewDaemonTaskService(tx, projectRoot)
		}),
	)
	reviewSvc := pluginservice.NewReviewResultService(store,
		pluginservice.WithDesignStore(store),
		pluginservice.WithReleaseStore(store),
	)
	return NewProvider(Services{
		Projects:            pluginservice.NewProjectService(store),
		Epics:               pluginservice.NewEpicService(store),
		Journeys:            pluginservice.NewJourneyService(store),
		Releases:            pluginservice.NewReleaseService(store),
		Tasks:               taskSvc,
		Designs:             designSvc,
		ReviewResults:       reviewSvc,
		Decisions:           pluginservice.NewDecisionService(store),
		TaskDependencies:    pluginservice.NewTaskDependencyService(store),
		ReleaseDependencies: pluginservice.NewReleaseDependencyService(store),
		StatusLogReader:     taskSvc,
	})
}
