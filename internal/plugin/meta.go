package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// metaTimeout is the maximum time to wait for a meta component response.
const metaTimeout = 5 * time.Second

// QueryMetaSkill requests the skill.md content from a plugin's meta component.
// Returns the skill content as a string, or an error if the request fails.
// The caller should check ActiveComps["meta"] before calling this.
func QueryMetaSkill(ctx context.Context, transport Transport, pluginName string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, metaTimeout)
	defer cancel()

	return queryMetaContent(ctx, transport, pluginName, "skill", slog.LevelDebug)
}

func queryMetaContent(ctx context.Context, transport Transport, pluginName, method string, requestFailureLevel slog.Level) (string, error) {
	req := &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    method,
		Params:    json.RawMessage(`{}`),
		RequestID: uuid.NewString(),
	}
	route := "meta/" + method

	resp, err := transport.Send(ctx, req)
	if err != nil {
		slog.Log(ctx, requestFailureLevel, route+" request failed", "plugin", pluginName, "error", err)
		return "", fmt.Errorf("%s request failed: %w", route, err)
	}

	content, refusal := decodeMetaResult(resp.Result, pluginName, route)
	if refusal != nil {
		slog.WarnContext(ctx, "invalid meta result", "error", refusal, "details", refusal.Details)
		return "", refusal
	}
	if content == "" {
		slog.DebugContext(ctx, "plugin offers no meta content", "plugin", pluginName, "method", route)
	}
	return content, nil
}

func decodeMetaResult(result json.RawMessage, pluginName, route string) (string, *ProtocolError) {
	// A pointer distinguishes JSON null from a valid empty string.
	var content *string
	if utf8.Valid(result) && json.Unmarshal(result, &content) == nil && content != nil {
		return *content, nil
	}

	const expectedShape = "a JSON-encoded string"
	return "", &ProtocolError{
		Code:    "INVALID_RESULT",
		Message: fmt.Sprintf("plugin %q %s must return %s", pluginName, route, expectedShape),
		Details: map[string]any{
			"error_kind":     "invalid_meta_result",
			"plugin":         pluginName,
			"method":         route,
			"expected_shape": expectedShape,
		},
	}
}

// ExtractMetaWorkflow requests the default workflow YAML from a plugin's meta
// component and writes it to .weft/workflows/<plugin-name>.yaml if the file
// does not already exist. This preserves any user customizations.
// The caller should check ActiveComps["meta"] before calling this.
func ExtractMetaWorkflow(ctx context.Context, transport Transport, pluginName, projectRoot string) {
	extractMetaWorkflow(ctx, transport, pluginName, projectRoot, os.MkdirAll)
}

func extractMetaWorkflow(ctx context.Context, transport Transport, pluginName, projectRoot string, mkdirAll func(string, os.FileMode) error) {
	workflowPath := filepath.Join(projectRoot, ".weft", "workflows", pluginName+".yaml")

	// Skip if file already exists (user may have customized it).
	if _, err := os.Stat(workflowPath); err == nil {
		slog.Debug("meta/workflow: skipping extraction, file already exists",
			"plugin", pluginName, "path", workflowPath)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, metaTimeout)
	defer cancel()

	content, err := queryMetaContent(ctx, transport, pluginName, "workflow", slog.LevelWarn)
	if err != nil || content == "" {
		return
	}

	if metaWorkflowWriteSkipped(ctx, pluginName, workflowPath) {
		return
	}
	// Ensure the workflows directory exists.
	workflowDir := filepath.Dir(workflowPath)
	if err := mkdirAll(workflowDir, 0755); err != nil {
		slog.Warn("meta/workflow: failed to create workflows directory",
			"plugin", pluginName, "error", err)
		return
	}

	if metaWorkflowWriteSkipped(ctx, pluginName, workflowPath) {
		return
	}
	if err := os.WriteFile(workflowPath, []byte(content), 0644); err != nil {
		slog.Warn("meta/workflow: failed to write workflow file",
			"plugin", pluginName, "path", workflowPath, "error", err)
		return
	}

	slog.Info("meta/workflow: extracted default workflow",
		"plugin", pluginName, "path", workflowPath)
}

// Retrieval succeeded; an expired invocation cannot authorize another effect.
func metaWorkflowWriteSkipped(ctx context.Context, pluginName, path string) bool {
	if err := ctx.Err(); err != nil {
		slog.Warn("meta/workflow: workflow response received successfully; file write skipped because context is done", "plugin", pluginName, "path", path, "reason", err)
		return true
	}
	return false
}
