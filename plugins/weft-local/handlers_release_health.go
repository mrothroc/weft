package weftlocal

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/releases"
)

type releaseHealthParams struct {
	ReleaseID string `json:"release_id"`
	ID        string `json:"id"`
	Include   string `json:"include"`
}

func (p *Plugin) registerReleaseHealthHandler() {
	registerHandler(p, "releases", "health", "release", func(ctx context.Context, req releaseHealthParams) (HandlerResult, error) {
		if req.Include != "" && req.Include != "project" && req.Include != "tasks" && req.Include != "full" {
			return HandlerResult{}, invalidParams("include must be project, tasks, or full")
		}
		release, err := p.services.entity.Releases.Get(ctx, coalesceID(req.ReleaseID, req.ID))
		if err != nil {
			return HandlerResult{}, err
		}
		resp := shared.HealthResponse{Release: shared.ReleaseSummary{ID: release.ID, ProjectID: release.ProjectID, Name: release.Name, Status: release.Status}}
		var statuses []string
		for offset := 0; ; offset += 200 {
			tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{ReleaseID: release.ID, Limit: 200, Offset: offset})
			if err != nil {
				return HandlerResult{}, err
			}
			for _, task := range tasks {
				statuses = append(statuses, string(task.Status))
				if req.Include != "project" {
					resp.Tasks = append(resp.Tasks, shared.TaskSummary{ID: task.ID, Title: task.Title, Status: string(task.Status), Priority: task.Priority})
				}
			}
			if len(tasks) < 200 {
				break
			}
		}
		resp.Metrics = shared.ComputeMetrics(statuses)
		resp.HealthClassification = shared.HealthClassification(release.Status, resp.Metrics)
		if req.Include == "project" || req.Include == "full" {
			project, err := p.services.entity.Projects.Get(ctx, release.ProjectID)
			if err != nil {
				return HandlerResult{}, err
			}
			resp.Project = &shared.ProjectSummary{ID: project.ID, Name: project.Name, Status: project.Status}
		}
		return result(resp), nil
	})
}
