package plugin

import coretransport "wefthq.dev/weft/core/plugin/transport"

// Semantic protocol error codes — re-exported from core/plugin/transport so
// host-side packages that already alias core/plugin get the canonical wire
// error vocabulary without importing the transport package directly.
const (
	ProtocolCodeNotFound      = coretransport.ProtocolCodeNotFound
	ProtocolCodeConflict      = coretransport.ProtocolCodeConflict
	ProtocolCodeInvalid       = coretransport.ProtocolCodeInvalid
	ProtocolCodeUnauthorized  = coretransport.ProtocolCodeUnauthorized
	ProtocolCodeForbidden     = coretransport.ProtocolCodeForbidden
	ProtocolCodeInternal      = coretransport.ProtocolCodeInternal
	ProtocolCodePluginCrashed = coretransport.ProtocolCodePluginCrashed
	ProtocolCodeTimeout       = coretransport.ProtocolCodeTimeout
)

// Non-semantic protocol-framing and fallback codes — re-exported from
// core/plugin/transport for host-side packages that already alias core/plugin.
const (
	ProtocolCodeInvalidMessage   = coretransport.ProtocolCodeInvalidMessage
	ProtocolCodeInvalidRequest   = coretransport.ProtocolCodeInvalidRequest
	ProtocolCodeInternalFallback = coretransport.ProtocolCodeInternalFallback
)
