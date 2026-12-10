// Package plugin provides the host-side plugin system. Protocol types are
// defined in core/plugin and re-exported here for backward compatibility.
package plugin

import coreplugin "wefthq.dev/weft/core/plugin"

// Protocol message type constants — re-exported from core/plugin.
const (
	TypeRequest      = coreplugin.TypeRequest
	TypeResponse     = coreplugin.TypeResponse
	TypeProgress     = coreplugin.TypeProgress
	TypeInit         = coreplugin.TypeInit
	TypeInitResponse = coreplugin.TypeInitResponse
	TypeShutdown     = coreplugin.TypeShutdown
)

// Semantic protocol error codes — re-exported from core/plugin. These are the
// canonical {code} vocabulary for ProtocolError; producers emit them and
// domain-layer mappers switch on them instead of transport-specific artifacts.
const (
	ProtocolCodeNotFound      = coreplugin.ProtocolCodeNotFound
	ProtocolCodeConflict      = coreplugin.ProtocolCodeConflict
	ProtocolCodeInvalid       = coreplugin.ProtocolCodeInvalid
	ProtocolCodeUnauthorized  = coreplugin.ProtocolCodeUnauthorized
	ProtocolCodeForbidden     = coreplugin.ProtocolCodeForbidden
	ProtocolCodeInternal      = coreplugin.ProtocolCodeInternal
	ProtocolCodePluginCrashed = coreplugin.ProtocolCodePluginCrashed
	ProtocolCodeTimeout       = coreplugin.ProtocolCodeTimeout
)

// Non-semantic protocol-framing and fallback codes — re-exported from
// core/plugin for backward-compatible host package aliases.
const (
	ProtocolCodeInvalidMessage   = coreplugin.ProtocolCodeInvalidMessage
	ProtocolCodeInvalidRequest   = coreplugin.ProtocolCodeInvalidRequest
	ProtocolCodeInternalFallback = coreplugin.ProtocolCodeInternalFallback
)

// Protocol types — canonical definitions in core/plugin.
// Type aliases ensure wire compatibility and zero consumer changes.
type (
	Request         = coreplugin.Request
	Response        = coreplugin.Response
	ProtocolError   = coreplugin.ProtocolError
	Progress        = coreplugin.Progress
	InitMessage     = coreplugin.InitMessage
	InitResponse    = coreplugin.InitResponse
	ShutdownMessage = coreplugin.ShutdownMessage
	MessageEnvelope = coreplugin.MessageEnvelope
	Message         = coreplugin.Message
	ProgressFunc    = coreplugin.ProgressFunc
	Transport       = coreplugin.Transport
)

// WithProtocolErrorText preserves an existing refusal's text while keeping the
// structured protocol error available through errors.As.
func WithProtocolErrorText(cause *ProtocolError, text string) error {
	return &protocolErrorText{text: text, cause: cause}
}

type protocolErrorText struct {
	text  string
	cause *ProtocolError
}

func (e *protocolErrorText) Error() string { return e.text }

func (e *protocolErrorText) Unwrap() error {
	if e == nil || e.cause == nil {
		return nil
	}
	return e.cause
}

// WithProgress re-exports core/plugin.WithProgress.
var WithProgress = coreplugin.WithProgress

// ProgressFromContext re-exports core/plugin.ProgressFromContext.
var ProgressFromContext = coreplugin.ProgressFromContext

// WithReviewFocus, ReviewFocusFromContext, ReviewRoute, WithReviewRoute,
// and ReviewRouteFromContext are defined in review_context.go in this package.
// They are NOT re-exported from core/plugin here. The backcompat copies that
// previously lived in core/plugin/transport.go were deleted in R2 Phase 2.
