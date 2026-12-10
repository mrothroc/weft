package sharedtasks_test

import (
	pluginservice "wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
)

// fromCollaborators keeps the legacy adapter tests concise without restoring
// the production sharedtasks -> internal/service dependency. It lives in the
// external test package because internal/service now imports sharedtasks for
// TaskService.Claim delegation; a same-package export_test helper would form
// the same cycle while compiling tests.
func fromCollaborators(c pluginservice.TaskSharedHandlerCollaborators) sharedtasks.LocalDeps {
	return sharedtasks.LocalDeps{
		ImplementationEntryCheck: c.ImplementationEntryCheck,
		TaskStore:                c.Tasks,
		LifecycleStore:           c.Lifecycle,
		StatusLogStore:           c.StatusLog,
		WorkLogStore:             c.WorkLog,
		AgentStore:               c.Agents,
		ProjectStore:             c.Projects,
		ProcessResolver:          c.Resolver,
		DesignCheck:              c.DesignCheck,
		TransitionCheck:          c.TransitionCheck,
		PrerequisiteCheck:        c.PrerequisiteCheck,
		ClaimAuthorshipCheck:     c.ClaimAuthorshipCheck,
	}
}
