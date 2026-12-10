package workspacescope

import (
	"encoding/json"
	scope "wefthq.dev/weft/sdlc-contract/workspacescope"
)

// Echo augments an existing response without discarding its other filter metadata.
func Echo(raw json.RawMessage, resolved scope.Result, filters map[string]any) (json.RawMessage, error) {
	var response map[string]json.RawMessage
	if err := json.Unmarshal(raw, &response); err != nil {
		return nil, err
	}
	applied := map[string]any{}
	if prior := response["applied_filters"]; len(prior) > 0 {
		if err := json.Unmarshal(prior, &applied); err != nil {
			return nil, err
		}
	}
	if applied == nil {
		applied = map[string]any{}
	}
	for k, v := range filters {
		if text, ok := v.(string); ok && text == "" {
			delete(applied, k)
			continue
		}
		applied[k] = v
	}
	ids := resolved.ProjectIDs
	if ids == nil {
		ids = []string{}
	}
	applied["scope"] = map[string]any{"project_ids": ids, "all_projects": resolved.AllProjects}
	applied["source"] = resolved.Source
	delete(applied, "workspace")
	if resolved.Source == "workspace" {
		applied["workspace"] = map[string]string{"id": resolved.WorkspaceID, "name": resolved.WorkspaceName}
	}
	encoded, err := json.Marshal(applied)
	if err != nil {
		return nil, err
	}
	response["applied_filters"] = encoded
	return json.Marshal(response)
}
