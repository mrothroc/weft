package weftlocal

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/internal/mcp"

	coreplugin "wefthq.dev/weft/core/plugin"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// emptyProjectsResult preserves structured guidance and uses the existing
// neutral rendering envelope to make the next step visible in the plain CLI.
func emptyProjectsResult(base HandlerResult) HandlerResult {
	return HandlerResult{value: base.value, encode: func(v any) (json.RawMessage, error) {
		raw, err := base.encode(v)
		if err != nil {
			return nil, err
		}
		var merged map[string]any
		if err := json.Unmarshal(raw, &merged); err != nil {
			return nil, err
		}
		var envelope struct {
			Guidance mcp.PatternGuidance `json:"pattern_guidance"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, err
		}
		advice := ""
		if len(envelope.Guidance.RequiredActions) > 0 {
			advice = "Next step: " + envelope.Guidance.RequiredActions[0].Command + "\n"
		}
		merged["_weft_cli"] = coreplugin.CLIControl{Stdout: string(raw) + "\n", Stderr: advice}
		return marshalResult(merged)
	}}
}

func (p *Plugin) projectsListResult(ctx context.Context, projects []model.Project, pg mcp.Pagination, status string) (HandlerResult, error) {
	if len(projects) == 0 && pg.Offset == 0 && status == "" {
		// The default active filter can hide an archived-only catalog.
		catalog, err := p.services.entity.Projects.List(ctx, storage.ProjectFilter{Limit: 1})
		if err != nil {
			return HandlerResult{}, err
		}
		if len(catalog) == 0 {
			return packListPage(p, projects, pg, func(_ []model.Project, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
				return emptyProjectsResult(guidedResult(page, guide.EmptyCatalogGuidance()))
			})
		}
	}
	return packListPage(p, projects, pg, nil)
}
