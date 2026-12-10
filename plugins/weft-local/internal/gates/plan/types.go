package plan

import (
	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/sdlc-contract/plangate"
)

// Design-related status constants. Derived from the canonical generated
// weftlocalmodel.TaskStatus* values via string() conversion so the plan
// gate's status vocabulary cannot drift from the task lifecycle source of
// truth. Kept as plain strings (not the TaskStatus type) so existing
// string comparisons and string-keyed maps in this package keep compiling.
const (
	StatusNeedsDesign            = string(weftlocalmodel.TaskStatusNeedsDesign)
	StatusDesignReady            = string(weftlocalmodel.TaskStatusDesignReady)
	StatusReadyForImplementation = string(weftlocalmodel.TaskStatusReadyForImplementation)
	StatusInProgress             = string(weftlocalmodel.TaskStatusInProgress)
	StatusClaimed                = string(weftlocalmodel.TaskStatusClaimed)
	StatusCompleted              = string(weftlocalmodel.TaskStatusCompleted)
	StatusCancelled              = string(weftlocalmodel.TaskStatusCancelled)
	StatusBlocked                = string(weftlocalmodel.TaskStatusBlocked)
)

// Priority constants. Design coverage checks reference these rather than
// hardcoded strings, so priority values stay consistent with the domain model.
const (
	PriorityCritical = "critical"
	PriorityHigh     = "high"
	PriorityMedium   = "medium"
	PriorityLow      = "low"
)

// PlanTask represents a task within a plan, carrying the fields needed for
// completeness checks. This is the gate's view of a task, decoupled from
// the storage model.
type PlanTask struct {
	*weftlocalmodel.WSJFFactors
	// ID uniquely identifies the task.
	ID string
	// Title is the human-readable name of the task.
	Title string
	// AcceptanceCriteria defines the conditions for task completion.
	AcceptanceCriteria string
	// EstimatedHours is the effort estimate. Zero means no estimate provided.
	EstimatedHours float64
	// DependsOn lists task IDs that this task depends on (is blocked by).
	DependsOn []string
	// Status is the task's current workflow status (e.g. StatusNeedsDesign, StatusDesignReady).
	Status string
	// Description is the task description text.
	Description string
	// Priority is the task priority level (e.g. "critical", "high", "medium", "low").
	Priority string
}

// PlanInput captures the release plan and its tasks for evaluation by plan gates.
type PlanInput struct {
	// Release is the release being evaluated.
	Release weftlocalmodel.Release
	// Tasks are the tasks belonging to this release.
	Tasks []PlanTask
	// DependencyLookupFailed marks a known failure to read the release dependency graph.
	DependencyLookupFailed bool `json:"-"`

	// Only release-scoped evidence is populated here. seamGraph supplies the roster and task edges.
	releaseSeamEvidence plangate.Graph
}

// BuildPlanInput converts weft-local model tasks into the gate input.
func BuildPlanInput(release weftlocalmodel.Release, tasks []weftlocalmodel.Task, depMap map[string][]string) PlanInput {
	return PlanInput{
		Release: release,
		Tasks:   ModelTasksToPlanTasks(tasks, depMap),
	}
}

// ModelTasksToPlanTasks converts weftlocalmodel.Task slices to PlanTask slices. depMap
// provides task dependency data (task ID -> depends-on task IDs).
func ModelTasksToPlanTasks(tasks []weftlocalmodel.Task, depMap map[string][]string) []PlanTask {
	out := make([]PlanTask, len(tasks))
	for i, t := range tasks {
		out[i] = PlanTask{
			ID:                 t.ID,
			Title:              t.Title,
			AcceptanceCriteria: t.AcceptanceCriteria,
			EstimatedHours:     t.EstimatedHours,
			DependsOn:          depMap[t.ID],
			Status:             string(t.Status),
			Description:        t.Description,
			Priority:           t.Priority,
		}
		if t.TaskWSJF != nil {
			factors := t.WSJFFactors
			out[i].WSJFFactors = &factors
		}
	}
	return out
}
