package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"os"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	local "wefthq.dev/weft/plugins/weft-local/internal/workspacescope"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

// scopedReadParams is decoded only by the public scoped list/search actions.
// A pointer preserves the difference between omitted and explicitly blank IDs.
type scopedReadParams struct {
	OrderBy       string            `json:"order_by,omitempty"`
	ProjectID     *string           `json:"project_id,omitempty"`
	AllProjects   bool              `json:"all_projects,omitempty"`
	EpicID        string            `json:"epic_id,omitempty"`
	JourneyID     string            `json:"journey_id,omitempty"`
	ReleaseID     string            `json:"release_id,omitempty"`
	TaskID        string            `json:"task_id,omitempty"`
	Status        string            `json:"status,omitempty"`
	Priority      string            `json:"priority,omitempty"`
	AssignedAgent string            `json:"assigned_agent,omitempty"`
	DecisionType  string            `json:"type,omitempty"`
	Label         string            `json:"label,omitempty"`
	AllStatuses   bool              `json:"all_statuses,omitempty"`
	Query         string            `json:"query,omitempty"`
	Limit         int               `json:"limit,omitempty"`
	Offset        int               `json:"offset,omitempty"`
	Filter        *scopedTaskFilter `json:"filter,omitempty"`
	workerLanesParam
}

type scopedTaskFilter struct {
	ProjectID     *string `json:"project_id,omitempty"`
	AllProjects   bool    `json:"all_projects,omitempty"`
	EpicID        string  `json:"epic_id,omitempty"`
	JourneyID     string  `json:"journey_id,omitempty"`
	ReleaseID     string  `json:"release_id,omitempty"`
	Status        string  `json:"status,omitempty"`
	Priority      string  `json:"priority,omitempty"`
	AssignedAgent string  `json:"assigned_agent,omitempty"`
}

func (p *Plugin) resolveReadScope(ctx context.Context, project *string, all bool) (scope.Result, error) {
	store, _ := p.store.(storage.WorkspaceStore)
	resolved := local.Resolve(ctx, store, os.Getenv("WEFT_WORKSPACE"), scope.Request{ProjectID: project, AllProjects: all})
	if resolved.Code != "" {
		return resolved, &ProtocolError{Code: resolved.Code, Message: resolved.Message}
	}
	return resolved, nil
}

func resolvedProjects(resolved scope.Result) []string {
	if resolved.AllProjects {
		return nil
	}
	return resolved.ProjectIDs
}

func scopedReadResult(base HandlerResult, resolved scope.Result, applied map[string]any) HandlerResult {
	return HandlerResult{value: base.value, encode: func(v any) (json.RawMessage, error) {
		raw, err := base.encode(v)
		if err != nil {
			return nil, err
		}
		raw, err = local.Echo(raw, resolved, applied)
		if err != nil {
			return nil, err
		}
		// Timestamp-isolation responses also carry CLI stdout inside the neutral envelope.
		if !bytes.Contains(raw, []byte(`"_weft_cli"`)) {
			return raw, nil
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		if control, ok := obj["_weft_cli"]; ok {
			var cli coreplugin.CLIControl
			if err := json.Unmarshal(control, &cli); err != nil {
				return nil, err
			}
			stdout, err := local.Echo(json.RawMessage(cli.Stdout), resolved, applied)
			if err != nil {
				return nil, err
			}
			cli.Stdout = string(stdout) + "\n"
			obj["_weft_cli"], err = json.Marshal(cli)
			if err != nil {
				return nil, err
			}
			return json.Marshal(obj)
		}
		return raw, nil
	}}
}

func scopedPage[T any](p *Plugin, items []T, err error, pg mcp.Pagination, resolved scope.Result, applied map[string]any) (HandlerResult, error) {
	if err != nil {
		return HandlerResult{}, err
	}
	return packListPage(p, items, pg, func(_ []T, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
		return scopedReadResult(result(page), resolved, applied)
	})
}
