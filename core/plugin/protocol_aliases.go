package plugin

import coretransport "wefthq.dev/weft/core/plugin/transport"

// Message type constants for the stdio protocol.
const (
	TypeRequest      = coretransport.TypeRequest
	TypeResponse     = coretransport.TypeResponse
	TypeProgress     = coretransport.TypeProgress
	TypeInit         = coretransport.TypeInit
	TypeInitResponse = coretransport.TypeInitResponse
	TypeShutdown     = coretransport.TypeShutdown
)

// Protocol envelope types are aliases to the shared core/plugin/transport
// definitions so host and plugin binaries cannot drift into parallel wire
// shapes. These aliases are hand-maintained (NOT generated): core/plugin/transport
// is the single Go source of truth for the wire shapes, and the JSON Schemas in
// specs/plugin/schemas/*.json are the human-readable spec — keep the two in sync
// by hand when the protocol changes. The schema_conformance_test.go in
// core/plugin/transport guards that the schemas and the Go structs agree.
// (This file historically carried a "Code generated ... DO NOT EDIT" header and
// a _gen name, but no generator ever produced it; both were removed as
// vestigial.)
type (
	MessageEnvelope = coretransport.MessageEnvelope
	InitMessage     = coretransport.InitMessage
	InitResponse    = coretransport.InitResponse
	Request         = coretransport.Request
	Response        = coretransport.Response
	Progress        = coretransport.Progress
	ShutdownMessage = coretransport.ShutdownMessage
	ProtocolError   = coretransport.ProtocolError
)
