package gateprovider

import (
	"encoding/json"
	"fmt"

	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

// decodePlanReviewInput decodes the project-data wire shape emitted by the
// MCP/review pipeline into the plangate.PlanInput consumed by plan_review.
func decodePlanReviewInput(raw json.RawMessage) (plangate.PlanInput, error) {
	var native plangate.PlanInput
	if err := json.Unmarshal(raw, &native); err != nil {
		return plangate.PlanInput{}, err
	}
	if native.Release.ID != "" || len(native.Tasks) > 0 {
		for _, task := range native.Tasks {
			if err := model.ValidateWSJFFactors(task.WSJFFactors); err != nil {
				return plangate.PlanInput{}, fmt.Errorf("task %s: %w", task.ID, err)
			}
		}
		return native, nil
	}

	var data planReviewProjectData
	if err := json.Unmarshal(raw, &data); err != nil {
		return plangate.PlanInput{}, err
	}

	depMap := make(map[string][]string)
	for _, dep := range data.TaskDependencies {
		if dep.DependentTaskID == "" || dep.BlockingTaskID == "" {
			continue
		}
		depMap[dep.DependentTaskID] = append(depMap[dep.DependentTaskID], dep.BlockingTaskID)
	}

	// The plan gate (plugin canonical) consumes plugin model.Release;
	// the JSON wire shape is decoded into plugin's type directly here.
	release := model.Release{
		ID:          data.ReleaseInfo.CurrentRelease.ID,
		ProjectID:   data.Project.ID,
		Name:        data.ReleaseInfo.CurrentRelease.Name,
		Description: data.ReleaseInfo.CurrentRelease.Description,
		Status:      data.ReleaseInfo.CurrentRelease.Status,
	}

	var tasks []plangate.PlanTask
	for _, epic := range data.Project.Epics {
		for _, journey := range epic.UserJourneys {
			for _, task := range journey.Tasks {
				if err := model.ValidateWSJFFactors(task.WSJFFactors); err != nil {
					return plangate.PlanInput{}, fmt.Errorf("task %s: %w", task.ID, err)
				}
				tasks = append(tasks, plangate.PlanTask{
					WSJFFactors:        task.WSJFFactors,
					ID:                 task.ID,
					Title:              firstNonEmpty(task.Title, task.Name),
					AcceptanceCriteria: task.AcceptanceCriteria,
					EstimatedHours:     task.EstimatedHours,
					DependsOn:          depMap[task.ID],
					Status:             task.Status,
					Description:        task.Description,
					Priority:           task.Priority,
				})
			}
		}
	}

	return plangate.PlanInput{
		Release: release,
		Tasks:   tasks,
	}, nil
}

type planReviewProjectData struct {
	Project struct {
		ID    string           `json:"id"`
		Epics []planReviewEpic `json:"epics"`
	} `json:"project"`
	ReleaseInfo struct {
		CurrentRelease struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Status      string `json:"status"`
			Description string `json:"description"`
		} `json:"current_release"`
	} `json:"release_info"`
	TaskDependencies []planReviewDependency `json:"task_dependencies"`
}

type planReviewEpic struct {
	UserJourneys []planReviewJourney `json:"user_journeys"`
}

type planReviewJourney struct {
	Tasks []planReviewTask `json:"tasks"`
}

type planReviewTask struct {
	*model.WSJFFactors
	ID                 string  `json:"id"`
	Name               string  `json:"name"`
	Title              string  `json:"title"`
	Status             string  `json:"status"`
	Priority           string  `json:"priority"`
	Description        string  `json:"description"`
	AcceptanceCriteria string  `json:"acceptance_criteria"`
	EstimatedHours     float64 `json:"estimated_hours"`
}

type planReviewDependency struct {
	BlockingTaskID  string `json:"blocking_task_id"`
	DependentTaskID string `json:"dependent_task_id"`
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
