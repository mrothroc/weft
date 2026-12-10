package routing

import (
	"fmt"
	"sort"

	"wefthq.dev/weft/core/plugin"
)

// Stable ProtocolError Codes emitted by RouteRegistry.Dispatch. These mirror
// the codes the legacy internal/plugin.ToolsHandler and the cloud plugin's
// tools.Handler already emit — the contract preserves the OODA error
// vocabulary so consumers (CLI, MCP, installed plugins) need no translation.
const (
	// CodeInvalidParams is returned when the wire envelope or arguments are
	// structurally invalid: malformed JSON, missing/empty tool, missing /
	// empty / non-string action.
	CodeInvalidParams = "INVALID_PARAMS"

	// CodeUnknownTool is returned when no Route is registered under the
	// requested tool name. The Message carries the sorted list of available
	// tools so the caller's OODA loop has the data it needs to recover.
	CodeUnknownTool = "UNKNOWN_TOOL"

	// CodeUnknownVerb is returned when a Route declared Verbs but the
	// invocation's action does not map to any declared Verb. Routes with an
	// empty Verbs slice skip this check (backwards-compatible default).
	CodeUnknownVerb = "UNKNOWN_VERB"

	// CodeToolError is the wrap code for non-ProtocolError errors returned by
	// a Dispatcher. The wrapped Message includes the tool name and the
	// underlying error text so diagnostic information is not lost.
	CodeToolError = "TOOL_ERROR"
)

// errInvalidParams builds a CodeInvalidParams ProtocolError.
func errInvalidParams(msg string) *plugin.ProtocolError {
	return &plugin.ProtocolError{Code: CodeInvalidParams, Message: msg}
}

// errInvalidParamsf builds a CodeInvalidParams ProtocolError with formatted message.
func errInvalidParamsf(format string, args ...any) *plugin.ProtocolError {
	return &plugin.ProtocolError{Code: CodeInvalidParams, Message: fmt.Sprintf(format, args...)}
}

// errUnknownTool builds a CodeUnknownTool ProtocolError with the available-
// list embedded in the Message. The OODA-friendly available-list is
// load-bearing: it matches the behavior of the cloud plugin's tools/handler.go and
// the legacy ToolsHandler, and follows the OODA loop principle in
// docs/maintainer-guide.md. The
// caller (RouteRegistry.toolNamesLocked) supplies a pre-sorted slice; this
// helper does not re-sort.
func errUnknownTool(name string, available []string) *plugin.ProtocolError {
	return &plugin.ProtocolError{
		Code:    CodeUnknownTool,
		Message: fmt.Sprintf("unknown tool %q; available: %v", name, available),
	}
}

// errUnknownVerb builds a CodeUnknownVerb ProtocolError naming the declared
// verb set so the caller can correct the dispatch.
func errUnknownVerb(tool, action string, allowed []Verb) *plugin.ProtocolError {
	allowedStrings := make([]string, len(allowed))
	for i, v := range allowed {
		allowedStrings[i] = string(v)
	}
	sort.Strings(allowedStrings)
	return &plugin.ProtocolError{
		Code:    CodeUnknownVerb,
		Message: fmt.Sprintf("tool %q does not accept action %q; allowed verbs: %v", tool, action, allowedStrings),
	}
}

// errToolError wraps a non-ProtocolError dispatcher error as a TOOL_ERROR
// ProtocolError, preserving the underlying message in the human-readable text.
func errToolError(tool string, cause error) *plugin.ProtocolError {
	return &plugin.ProtocolError{
		Code:    CodeToolError,
		Message: fmt.Sprintf("tool %q failed: %v", tool, cause),
	}
}
