package weftlocal

import (
	"encoding/json"
	"fmt"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// taskReadRecord projects the get/list record while preserving fields and
// JSON encodings from the store model, including embedded WSJF values.
type taskReadRecord struct {
	model.Task
	Name          string `json:"name"`
	AssignedAgent string `json:"assigned_agent"`
	// These two fields shadow the embedded JSON tags and are always omitted.
	Title      *string `json:"title,omitempty"`
	AssignedTo *string `json:"assigned_to,omitempty"`
}

func taskForRead(task model.Task) taskReadRecord {
	return taskReadRecord{Task: task, Name: task.Title, AssignedAgent: task.AssignedTo}
}

func result(v any) HandlerResult {
	return HandlerResult{value: v, encode: marshalResult}
}

func listResult(v any) HandlerResult {
	return HandlerResult{value: v, encode: listEnvelope}
}

// parsePagination converts typed limit/offset ints to a mcp.Pagination value,
// applying the same defaults and caps as the MCP tool layer (mcp.ParsePagination).
// Use this in stdio handler list actions where the request struct carries int fields
// rather than map[string]any.
func parsePagination(limit, offset int) mcp.Pagination {
	if limit <= 0 {
		limit = mcp.DefaultLimit
	}
	if limit > mcp.MaxLimit {
		limit = mcp.MaxLimit
	}
	return mcp.Pagination{Limit: limit, Offset: offset}
}

func deletedResult() HandlerResult {
	return result(map[string]bool{"deleted": true})
}

// guidedResult wraps an entity value together with pattern guidance, merging
// the guidance into the entity's top-level JSON object under "pattern_guidance"
// (mirroring internal/mcp.GuidedResult / the tools-layer guidedToolResult). The
// guidance is advisory and additive — callers that don't inspect it see the
// entity unchanged. When the entity does not marshal to a JSON object (e.g. a
// bare array) the result falls back to a {data, pattern_guidance} wrapper.
func guidedResult(value any, guidance mcp.PatternGuidance) HandlerResult {
	return HandlerResult{
		value: value,
		encode: func(v any) (json.RawMessage, error) {
			entityBytes, err := json.Marshal(v)
			if err != nil {
				return nil, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal guided result: %v", err)}
			}
			var merged map[string]any
			if err := json.Unmarshal(entityBytes, &merged); err != nil || merged == nil {
				return marshalResult(map[string]any{
					"data":             v,
					"pattern_guidance": guidance,
				})
			}
			delete(merged, "pattern_guidance")
			merged["pattern_guidance"] = guidance
			return marshalResult(merged)
		},
	}
}

// marshalResult marshals v to JSON, returning a ProtocolError on failure.
func marshalResult(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal result: %v", err)}
	}
	return data, nil
}

// listEnvelope wraps a slice in {"data": [...]} for consistency with core's
// list response format.
func listEnvelope(v any) (json.RawMessage, error) {
	inner, err := json.Marshal(v)
	if err != nil {
		return nil, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("marshal list: %v", err)}
	}
	return json.Marshal(map[string]json.RawMessage{"data": inner})
}

// taskListResult preserves items/pagination and any guidance, adding an explicit
// isolation report. The neutral CLI envelope delivers stderr through the host;
// writing the subprocess stderr directly would only reach host debug logging.
func taskListResult(base HandlerResult, isolation *sqlite.TaskIsolationError) HandlerResult {
	return HandlerResult{value: base.value, encode: func(v any) (json.RawMessage, error) {
		raw, err := base.encode(v)
		if err != nil {
			return nil, err
		}
		var merged map[string]any
		if err := json.Unmarshal(raw, &merged); err != nil {
			return nil, err
		}
		isolated := []*sqlite.TimestampParseError{}
		if isolation != nil {
			isolated = isolation.IsolatedTasks
		}
		merged["isolated_count"] = len(isolated)
		merged["isolated_tasks"] = isolated
		if len(isolated) == 0 {
			return marshalResult(merged)
		}
		merged["recovery"] = sqlite.TaskTimestampRecovery
		stdout, err := marshalResult(merged)
		if err != nil {
			return nil, err
		}
		merged["_weft_cli"] = coreplugin.CLIControl{Stdout: string(stdout) + "\n", Stderr: isolation.Error() + "\n"}
		return marshalResult(merged)
	}}
}
