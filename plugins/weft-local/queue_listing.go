package weftlocal

import (
	"context"
	"sort"

	daemonscheduler "wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

var openReleaseStatuses = []string{"planned", "in_progress"}

// sdlcDispatchableStatuses are the SDLC task statuses that make a task
// eligible for dispatch. The mapping is plugin-owned and lives here, not
// in the generic host scheduler.
var sdlcDispatchableStatuses = map[model.TaskStatus]bool{
	model.TaskStatusTodo:                   true,
	model.TaskStatusReadyForImplementation: true,
}

// sdlcResolvesDependentStatuses are the SDLC task statuses that count as
// "done" for dependency-resolution purposes. The mapping is plugin-owned.
var sdlcResolvesDependentStatuses = map[model.TaskStatus]bool{
	model.TaskStatusCompleted: true,
	model.TaskStatusCancelled: true,
}

// sdlcPriorityRanks maps SDLC priority labels to numeric ranks (lower = higher
// priority). Plugin-owned; the generic scheduler receives pre-computed ints.
var sdlcPriorityRanks = map[string]int{
	"critical": 0,
	"high":     1,
	"medium":   2,
	"low":      3,
}

// sdlcPriorityRank returns the numeric rank for an SDLC priority label.
// Unknown priorities sort after "low".
func sdlcPriorityRank(priority string) int {
	if r, ok := sdlcPriorityRanks[priority]; ok {
		return r
	}
	return 4
}

// ListWorkForScopes returns WorkCandidate and WorkDep slices for the given scope
// (release) IDs. SDLC status and priority are mapped to neutral scheduler role
// booleans and numeric ranks here, keeping domain knowledge in the plugin.
func ListWorkForScopes(ctx context.Context, store queueFrontierStore, scopeIDs []string) ([]daemonscheduler.WorkCandidate, []daemonscheduler.WorkDep, error) {
	candidates := make([]daemonscheduler.WorkCandidate, 0)
	workDeps := make([]daemonscheduler.WorkDep, 0)
	allTaskIDs := make([]string, 0)

	// Batch the per-release task listing into a single storage round-trip
	// (SQLite serves it as one chunked `release_id IN (...)` query) instead
	// of one ListTasks call per scope. To preserve the previous candidate
	// ordering (and therefore identical scheduler tie-breaking), group the
	// batched result by release and re-emit candidates in the original
	// scopeIDs order, each release's tasks in their storage order.
	tasksByRelease := make(map[string][]model.Task, len(scopeIDs))
	if len(scopeIDs) > 0 {
		allTasks, err := store.ListTasksForReleases(ctx, scopeIDs)
		if err != nil {
			return nil, nil, err
		}
		for _, task := range allTasks {
			tasksByRelease[task.ReleaseID] = append(tasksByRelease[task.ReleaseID], task)
		}
	}

	for _, scopeID := range scopeIDs {
		for _, task := range tasksByRelease[scopeID] {
			allTaskIDs = append(allTaskIDs, task.ID)
			candidates = append(candidates, daemonscheduler.WorkCandidate{
				ID:                 task.ID,
				ScopeID:            task.ReleaseID,
				PriorityRank:       sdlcPriorityRank(task.Priority),
				Dispatchable:       sdlcDispatchableStatuses[task.Status],
				ResolvesDependents: sdlcResolvesDependentStatuses[task.Status],
				LeaseHeld:          task.ClaimedBy != "",
			})
		}
	}

	if len(allTaskIDs) > 0 {
		deps, err := store.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskIDs: allTaskIDs})
		if err != nil {
			return nil, nil, err
		}
		for _, dep := range deps {
			workDeps = append(workDeps, daemonscheduler.WorkDep{
				ItemID:          dep.TaskID,
				DependsOnItemID: dep.DependsOnTaskID,
			})
		}
		sort.Slice(workDeps, func(i, j int) bool {
			if workDeps[i].ItemID == workDeps[j].ItemID {
				return workDeps[i].DependsOnItemID < workDeps[j].DependsOnItemID
			}
			return workDeps[i].ItemID < workDeps[j].ItemID
		})
	}

	return candidates, workDeps, nil
}

// ListAllOpenWork returns WorkCandidate and WorkDep slices for all tasks in
// open (planned/in_progress) releases.
func ListAllOpenWork(ctx context.Context, store queueFrontierStore) ([]daemonscheduler.WorkCandidate, []daemonscheduler.WorkDep, error) {
	releases, err := store.ListReleases(ctx, storage.ReleaseFilter{Statuses: openReleaseStatuses})
	if err != nil {
		return nil, nil, err
	}

	scopeIDs := make([]string, 0, len(releases))
	for _, release := range releases {
		scopeIDs = append(scopeIDs, release.ID)
	}

	return ListWorkForScopes(ctx, store, scopeIDs)
}
