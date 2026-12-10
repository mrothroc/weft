package plan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// LoadPlanInput reads the release, roster and dependency evidence from one
// committed snapshot. It returns the same roster for task scores.
func LoadPlanInput(ctx context.Context, store storage.Store, releaseID string) (PlanInput, []model.Task, error) {
	var release *model.Release
	var tasks []model.Task
	var dependencies []model.TaskDependency
	var edgeErr error
	var releaseEvidence plangate.Graph
	err := storage.ReadTx(ctx, store, func(tx storage.Store) error {
		var err error
		release, err = tx.GetRelease(ctx, releaseID)
		if err != nil {
			return fmt.Errorf("getting release: %w", err)
		}
		tasks, err = tx.ListTasks(ctx, storage.TaskFilter{ReleaseID: releaseID})
		if err != nil {
			return fmt.Errorf("getting release tasks: %w", err)
		}

		if len(tasks) > 0 {
			ids := make([]string, 0, len(tasks))
			for _, task := range tasks {
				ids = append(ids, task.ID)
			}
			dependencies, edgeErr = tx.ListTaskDependencies(ctx, storage.TaskDependencyFilter{TaskIDs: ids})
		}
		releaseEvidence = loadReleaseSeamEvidence(ctx, tx, release, tasks, dependencies, edgeErr == nil)
		return ctx.Err()
	})
	if err != nil {
		return PlanInput{}, nil, fmt.Errorf("reading plan snapshot: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return PlanInput{}, nil, fmt.Errorf("reading plan snapshot: %w", err)
	}

	edges := make(map[string][]string, len(tasks))
	if edgeErr != nil {
		slog.WarnContext(ctx, "release plan dependency lookup failed", "release_id", releaseID, "error", edgeErr)
	} else {
		for _, edge := range dependencies {
			edges[edge.TaskID] = append(edges[edge.TaskID], edge.DependsOnTaskID)
		}
	}

	input := BuildPlanInput(*release, tasks, edges)
	input.DependencyLookupFailed = edgeErr != nil
	input.releaseSeamEvidence = releaseEvidence
	return input, tasks, nil
}

// loadReleaseSeamEvidence uses only the store from the read transaction callback.
func loadReleaseSeamEvidence(ctx context.Context, tx storage.Store, release *model.Release, tasks []model.Task, dependencies []model.TaskDependency, edgesKnown bool) plangate.Graph {
	externalTasks := make(map[string]struct{})
	labelIDs := make(map[string]struct{})
	for _, task := range tasks {
		for _, reference := range plangate.ParseAnnotations(task.Description, task.AcceptanceCriteria).References {
			if reference.Kind == plangate.Requires {
				externalTasks[reference.TargetTaskID] = struct{}{}
			}
		}
		for _, id := range plangate.ReleaseLabelIDs(task.Description) {
			labelIDs[id] = struct{}{}
		}
	}
	if edgesKnown {
		for _, dependency := range dependencies {
			externalTasks[dependency.DependsOnTaskID] = struct{}{}
		}
	}
	for _, task := range tasks {
		delete(externalTasks, task.ID)
	}
	delete(labelIDs, release.ID)

	graph := plangate.Graph{ReleaseID: release.ID, ReleaseIDsKnown: true}
	if len(externalTasks) > 0 {
		graph.TaskMemberships = make(map[string]plangate.TaskMembership, len(externalTasks))
		for _, id := range slices.Sorted(maps.Keys(externalTasks)) {
			task, err := tx.GetTask(ctx, id)
			switch {
			case task == nil && errors.Is(err, model.ErrNotFound):
				graph.TaskMemberships[id] = plangate.TaskMembership{State: plangate.MembershipMissing}
			case err == nil && task != nil && task.ID == id:
				graph.TaskMemberships[id] = plangate.TaskMembership{State: plangate.MembershipPresent, ReleaseID: task.ReleaseID}
			default:
				graph.TaskMemberships[id] = plangate.TaskMembership{State: plangate.MembershipUnknown}
				slog.WarnContext(ctx, "release plan could not read task membership", "release_id", release.ID, "task_id", id, "error", err)
			}
		}
		if edgesKnown {
			dependencies, err := tx.ListReleaseDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: release.ID})
			if err != nil {
				slog.WarnContext(ctx, "release plan could not read release dependencies", "release_id", release.ID, "error", err)
			} else {
				graph.ReleaseEdgesKnown = true
				for _, dependency := range dependencies {
					graph.ReleaseEdges = append(graph.ReleaseEdges, plangate.ReleaseEdge{
						ReleaseID: dependency.ReleaseID, DependsOnReleaseID: dependency.DependsOnReleaseID,
					})
				}
			}
		}
	}

	for _, id := range slices.Sorted(maps.Keys(labelIDs)) {
		label, err := tx.GetRelease(ctx, id)
		switch {
		case label == nil && errors.Is(err, model.ErrNotFound):
		case err == nil && label != nil && label.ID == id:
			if label.ProjectID == release.ProjectID {
				graph.KnownReleaseIDs = append(graph.KnownReleaseIDs, id)
			}
		default:
			graph.ReleaseIDsKnown = false
			slog.WarnContext(ctx, "release plan could not resolve a description release label", "release_id", release.ID, "label_id", id, "error", err)
		}
	}
	if !graph.ReleaseIDsKnown {
		graph.KnownReleaseIDs = nil
	}
	return graph
}
