package plan

import (
	"testing"

	weftlocalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestBuildPlanInputUsesTaskLifecycleOnly(t *testing.T) {
	release := weftlocalmodel.Release{ID: "rel-1", Name: "v1"}
	tasks := []weftlocalmodel.Task{
		{ID: "task-1", Title: "Ready task", EstimatedHours: 2, Status: weftlocalmodel.TaskStatusReadyForImplementation},
		{ID: "task-2", Title: "Todo task", EstimatedHours: 3, Status: weftlocalmodel.TaskStatusTodo},
	}
	depMap := map[string][]string{"task-2": {"task-1"}}

	input := BuildPlanInput(release, tasks, depMap)
	if input.Tasks[0].Status != StatusReadyForImplementation {
		t.Fatalf("task-1 Status = %q, want %q", input.Tasks[0].Status, StatusReadyForImplementation)
	}
	if input.Tasks[1].DependsOn[0] != "task-1" {
		t.Fatalf("task-2 DependsOn = %v, want [task-1]", input.Tasks[1].DependsOn)
	}
	if input.Tasks[0].EstimatedHours != 2 {
		t.Fatalf("EstimatedHours = %v, want 2", input.Tasks[0].EstimatedHours)
	}
}
