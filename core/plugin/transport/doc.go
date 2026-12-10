// Package transport defines the wire-protocol contract between a host and a
// plugin process.
//
// This package is neutral transport code consumed by both sides of the stdio
// link: the host, which spawns plugin processes, and the plugin binary, which
// serves requests over its own stdin/stdout. It imports only the standard
// library: encoding/json, bufio, io, time, context, errors, and fmt. It does
// not depend on core/plugin, internal/plugin, or any plugin implementation.
//
// This is the weft stdio JSON envelope (request/response keyed by request_id).
// It is JSON-RPC-style but NOT strict JSON-RPC 2.0 (no jsonrpc:'2.0' field,
// no top-level id field).
package transport
