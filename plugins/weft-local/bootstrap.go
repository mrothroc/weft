package weftlocal

import (
	"wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type services struct {
	entity    entityServices
	workflow  workflowServices
	knowledge knowledgeServices
}

type entityServices struct {
	Projects    *service.ProjectService
	Tasks       *service.TaskService
	TaskDeps    *service.TaskDependencyService
	Releases    *service.ReleaseService
	ReleaseDeps *service.ReleaseDependencyService
	Epics       *service.EpicService
	Journeys    *service.JourneyService
}

type workflowServices struct {
	Designs            *service.DesignService
	DesignAttestations *service.DesignAttestationService
}

type knowledgeServices struct {
	Decisions *service.DecisionService
	Knowledge *service.KnowledgeService
}

func buildServices(store storage.Store, projectRoot string, enforceClaimAuthorship bool) *services {
	// Design enforcement is ON in the bundled plugin (no operator toggle). The
	// process definition distinguishes claimable design production from later
	// implementation work that must already have an approved design.
	taskSvc := runtimeinit.NewRootTaskService(store, projectRoot, enforceClaimAuthorship)
	attestationStore, _ := store.(storage.DesignAttestationTransactionStore)
	return &services{
		entity: entityServices{
			Projects:    service.NewProjectService(store),
			Tasks:       taskSvc,
			TaskDeps:    service.NewTaskDependencyService(store),
			Releases:    service.NewReleaseService(store),
			ReleaseDeps: service.NewReleaseDependencyService(store),
			Epics:       service.NewEpicService(store),
			Journeys:    service.NewJourneyService(store),
		},
		workflow: workflowServices{
			DesignAttestations: service.NewDesignAttestationService(attestationStore, taskSvc),
			Designs: service.NewDesignService(store,
				service.WithReviewResultStore(store),
				service.WithTaskLifecyclePort(taskSvc),
				service.WithTaskLifecyclePortFactory(func(tx storage.Store) service.TaskLifecyclePort {
					return runtimeinit.NewRootTaskService(tx, projectRoot, enforceClaimAuthorship)
				})),
		},
		knowledge: knowledgeServices{
			Decisions: service.NewDecisionService(store),
			Knowledge: service.NewKnowledgeService(store),
		},
	}
}
