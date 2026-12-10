package transport

// Semantic protocol error codes are the canonical machine-readable vocabulary
// carried in a ProtocolError.Code over the plugin/storage wire. They name the
// CATEGORY of failure (not-found, conflict, invalid input, …) independent of
// any particular transport encoding.
//
// Producers MUST emit these constants. Consumers (e.g. domain-layer error
// mappers) MUST switch on these constants, never on transport-specific
// artifacts such as raw HTTP status strings ("HTTP_404"). Translating a
// transport-specific status into one of these semantic codes is the job of the
// transport itself (see internal/plugin's HTTP status → code map), so nothing
// downstream of a transport ever has to know the wire encoding.
const (
	// ProtocolCodeNotFound — the requested entity does not exist.
	ProtocolCodeNotFound = "NOT_FOUND"
	// ProtocolCodeConflict — the request conflicts with current state
	// (e.g. uniqueness violation, optimistic-concurrency clash).
	ProtocolCodeConflict = "CONFLICT"
	// ProtocolCodeInvalid — the request parameters are invalid.
	ProtocolCodeInvalid = "INVALID_PARAMS"
	// ProtocolCodeUnauthorized — the caller is not authenticated.
	ProtocolCodeUnauthorized = "UNAUTHORIZED"
	// ProtocolCodeForbidden — the caller is authenticated but not permitted.
	ProtocolCodeForbidden = "FORBIDDEN"
	// ProtocolCodeInternal — an unexpected server-side failure.
	ProtocolCodeInternal = "INTERNAL_ERROR"
	// ProtocolCodePluginCrashed — the plugin subprocess crashed or became
	// unreachable mid-request.
	ProtocolCodePluginCrashed = "PLUGIN_CRASHED"
	// ProtocolCodeTimeout — the request exceeded its deadline.
	ProtocolCodeTimeout = "TIMEOUT"
)

// Non-semantic protocol-framing and fallback codes are also carried in
// ProtocolError.Code, but they describe the framing/envelope layer or a
// catch-all dispatcher fallback rather than a domain failure category. Keep
// them separate from the semantic vocabulary above so callers do not collapse
// request-body validation, malformed frames, and fallback failures into one
// meaning.
//
// ProtocolCodeInternalFallback is deliberately "INTERNAL", not
// ProtocolCodeInternal's "INTERNAL_ERROR". Do not "fix" these to match:
// daemonproto and weft-local pin "INTERNAL" as a distinct wire value.
const (
	// ProtocolCodeFrameTooLarge refuses one frame without implying process death.
	ProtocolCodeFrameTooLarge    = "FRAME_TOO_LARGE"
	ProtocolCodeInvalidMessage   = "INVALID_MESSAGE" // malformed envelope or unrecognized message type at the framing layer
	ProtocolCodeInvalidRequest   = "INVALID_REQUEST" // a well-framed request frame whose body failed to unmarshal
	ProtocolCodeInternalFallback = "INTERNAL"        // non-semantic catch-all for a dispatcher error that is not already a *ProtocolError; deliberately NOT "INTERNAL_ERROR"
)
