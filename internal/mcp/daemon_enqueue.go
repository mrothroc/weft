// MCP decodes dispatch intent and delegates preparation and execution to Service.
// It never invokes an engine directly or bypasses admission; invalid inputs and
// non-success terminal outcomes remain caller-visible errors.

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/placement"
	"wefthq.dev/weft/internal/plugin"
)

// Dispatch contracts are type-identical compatibility names. The daemon
// dispatch package owns their definitions and implementation.
type TaskEnqueuer = dispatch.TaskEnqueuer
type LocalQueueSpec = dispatch.LocalQueueSpec
type LocalQueueEnqueuer = dispatch.LocalQueueEnqueuer
type LocalEnqueuer = dispatch.LocalEnqueuer
type TaskCreator = dispatch.TaskCreator
type DispatchDeps = dispatch.DispatchDeps
type EnqueueRequest = dispatch.EnqueueRequest
type WorkflowEnqueueSpec = dispatch.WorkflowEnqueueSpec
type WorkspaceUploader = dispatch.WorkspaceUploader
type RetryableUploadError = dispatch.RetryableUploadError

const MaxWorkspaceUploadSize = dispatch.MaxWorkspaceUploadSize

var ErrWorkspaceTooLarge = dispatch.ErrWorkspaceTooLarge

func NewRetryableUploadError(msg string, retry, immediate bool) error {
	return dispatch.NewRetryableUploadError(msg, retry, immediate)
}

type enqueueResult = dispatch.EnqueueOutcome

func (t *DaemonTool) handleEnqueue(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	earlyAdhoc := dispatch.DispatchOutcome{Placement: "adhoc"}
	adhoc := strings.TrimSpace(StringArg(req.Params.Arguments, "placement")) == "adhoc"
	service := t.dispatchService()
	snapshot, err := service.SnapshotConfig()
	if err != nil {
		if adhoc {
			return renderAdhocDispatchOutcome(earlyAdhoc, err)
		}
		return gomcp.NewToolResultError(err.Error()), nil
	}
	input, err := decodeDispatchInput(req)
	if err != nil {
		if adhoc {
			return renderAdhocDispatchOutcome(earlyAdhoc, dispatch.InvalidAdhocInput(err))
		}
		return gomcp.NewToolResultError(err.Error()), nil
	}
	prepared, err := service.PrepareDispatch(ctx, input, snapshot)
	if err != nil {
		if placement.Named(input.Placement) {
			return namedDispatchFailure(input.Placement, err)
		}
		if _, ok := dispatch.AsWorkflowSelectionRefusal(err); ok {
			return nil, err
		}
		if adhoc {
			return renderAdhocDispatchOutcome(earlyAdhoc, err)
		}
		if dispatch.DiagnoseAdmissionPolicy(err) != nil {
			return nil, err
		}
		return gomcp.NewToolResultError(err.Error()), nil
	}
	defer prepared.FinalizeSession(ctx)
	result, err := prepared.Submit(ctx)
	if placement.Named(input.Placement) {
		if err != nil {
			if result.WorkspaceState != "" {
				return renderNamedAcceptedFailure(result, err), err
			}
			return namedDispatchFailure(input.Placement, err)
		}
		return JsonResult(result)
	}
	if result.Queue != nil {
		if err != nil {
			if result.Queue.RunID == "" {
				return gomcp.NewToolResultError(err.Error()), nil
			}
			response, renderErr := JsonResult(*result.Queue)
			if renderErr != nil {
				return nil, renderErr
			}
			response.IsError = true
			if result.Queue.AdhocDiagnostic != nil {
				return response, err
			}
			return response, nil
		}
		queue := *result.Queue
		if t.observe.metricsQuerier != nil {
			queue = t.addEngineRecommendation(ctx, queue, queue.Executor)
		}
		return JsonResult(queue)
	}
	if err != nil && result.RunID == "" {
		if adhoc {
			return renderAdhocDispatchOutcome(earlyAdhoc, err)
		}
		return gomcp.NewToolResultError(err.Error()), nil
	}
	// Preserve the frozen invocation observation, including a refused terminal,
	// rather than losing its identity or issuing a second provider report.
	return renderAdhocDispatchOutcome(result, err)
}

func renderNamedAcceptedFailure(result dispatch.DispatchOutcome, err error) *gomcp.CallToolResult {
	details := map[string]any{
		"placement": result.Placement, "run_id": result.RunID, "admission_key": result.AdmissionKey,
		"workspace_state": result.WorkspaceState, "retryable": true,
	}
	if plugin.IsDaemonRestartRequired(err) {
		details["retryable"] = false
		details["error_kind"] = "daemon_restart_required"
		return protocolErrorResult("CONFLICT", "Restart the daemon before replaying the exact admission key", details)
	}
	var observation *dispatch.PlacementTerminalObservationError
	if errors.As(err, &observation) {
		return protocolErrorResult("PLACEMENT_TERMINAL_OBSERVATION_REFUSED", observation.Error(), details)
	}
	var expired *daemonproto.WorkspaceAdmissionExpiredError
	if errors.As(err, &expired) {
		details["retryable"] = false
		return protocolErrorResult(expired.ErrorCode(), expired.Error(), details)
	}
	return protocolErrorResult("PLACEMENT_WORKSPACE_PENDING", "Workspace upload pending. An exact-key replay resumes the upload", details)
}

func namedDispatchFailure(name string, err error) (*gomcp.CallToolResult, error) {
	if dispatch.PlacementRefusalForDisplay(err) != nil {
		return nil, err
	}
	if _, ok := dispatch.AsWorkflowSelectionRefusal(err); ok {
		return nil, err
	}
	var providerErr *transport.ProtocolError
	if errors.As(err, &providerErr) {
		return gomcp.NewToolResultError(fmt.Sprintf("placement %q provider request failed", name)), nil
	}
	return gomcp.NewToolResultError(err.Error()), nil
}

func renderPlacementRefusal(err error) *gomcp.CallToolResult {
	wire := dispatch.PlacementRefusalForDisplay(err)
	if wire == nil {
		return nil
	}
	message := wire.Message
	if _, ok := wire.Details["retryable"]; !ok {
		message += " (retryable=false)"
	}
	return protocolErrorResult(wire.Code, message, wire.Details)
}

func renderPoolDispatchRefusal(diagnostic *dispatch.AdhocDiagnostic) (*gomcp.CallToolResult, error) {
	response, err := JsonResult(diagnostic)
	if err == nil {
		response.IsError = true
	}
	return response, err
}

// ParseProviderOptions is the exported form of parseProviderOptions so
// surface-neutral callers (e.g. the `weft tasks dispatch` CLI) reuse the exact
// same coercion the MCP enqueue path uses instead of duplicating the scalar
// stringification. It accepts a JSON object, a JSON-encoded object string, or a
// map, and yields a flat opaque string map (nil when empty).
func ParseProviderOptions(raw any) (map[string]string, error) {
	return parseProviderOptions(raw)
}

// parseProviderOptions coerces the raw provider_options MCP argument into an
// opaque map[string]string. It accepts either a JSON object (decoded by the MCP
// layer into map[string]any) or a JSON-encoded object string. The host never
// inspects specific keys — values are stringified and forwarded verbatim to the
// dispatch provider, which owns their meaning and validation. A nil/empty
// argument yields a nil map (no options).
func parseProviderOptions(raw any) (map[string]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case map[string]string:
		if len(v) == 0 {
			return nil, nil
		}
		return v, nil
	case map[string]any:
		return stringifyProviderOptions(v)
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return nil, nil
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(s), &obj); err != nil {
			return nil, errors.New("invalid provider_options: expected a JSON object")
		}
		return stringifyProviderOptions(obj)
	default:
		return nil, fmt.Errorf("invalid provider_options: expected a JSON object or JSON-encoded string, got %T", raw)
	}
}

// stringifyProviderOptions reduces a decoded JSON object to string values
// without interpreting any key. Scalar values are stringified; nested objects
// or arrays are rejected (provider options are a flat string map by contract).
func stringifyProviderOptions(obj map[string]any) (map[string]string, error) {
	if len(obj) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(obj))
	for k, val := range obj {
		switch tv := val.(type) {
		case string:
			out[k] = tv
		case bool:
			out[k] = fmt.Sprintf("%t", tv)
		case float64:
			out[k] = fmt.Sprintf("%v", tv)
		case nil:
			out[k] = ""
		default:
			return nil, errors.New("invalid provider_options: values must be scalar (string, number, bool)")
		}
	}
	return out, nil
}

func truncateTitle(s string, n int) string { return dispatch.TruncateTitle(s, n) }

// ModelValidator validates model names against a currently available model list.
// Implementations should return ErrModelValidationUnavailable when no model
// listing endpoint is configured so callers can fall back to accepting the
// model string for forward compatibility.
type ModelValidator interface {
	ListAvailableModels(ctx context.Context) ([]string, error)
}

// ErrModelValidationUnavailable signals that model validation should be
// skipped because no models endpoint is available.
var ErrModelValidationUnavailable = errors.New("model validation unavailable")
