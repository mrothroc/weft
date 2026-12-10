package embeddedstorage

import coreplugin "wefthq.dev/weft/internal/plugin"

type EmbeddedTransport = coreplugin.EmbeddedTransport
type HandlerFunc = coreplugin.HandlerFunc
type ProtocolError = coreplugin.ProtocolError
type Request = coreplugin.Request

const TypeRequest = coreplugin.TypeRequest

// StorageMethodPing re-exports the neutral storage readiness method name so the
// registration code emits the canonical wire method instead of a raw literal.
const StorageMethodPing = coreplugin.StorageMethodPing

// Semantic protocol error codes — re-exported so storage handlers in this
// package emit the canonical wire-error vocabulary instead of raw literals.
const (
	ProtocolCodeNotFound = coreplugin.ProtocolCodeNotFound
	ProtocolCodeConflict = coreplugin.ProtocolCodeConflict
	ProtocolCodeInvalid  = coreplugin.ProtocolCodeInvalid
	ProtocolCodeInternal = coreplugin.ProtocolCodeInternal
)

var NewEmbeddedTransport = coreplugin.NewEmbeddedTransport
