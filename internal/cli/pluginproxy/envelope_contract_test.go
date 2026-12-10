// Package pluginproxy compile-time contract: the dispatch bridge must use
// exactly the envelope types from core/plugin/transport, not parallel
// redefinitions. This file asserts that plugin.Request and plugin.Response
// (used by dispatch.go via bt.Transport.Send) are the same type as
// core/plugin/transport.Request and core/plugin/transport.Response.
//
// Because internal/plugin uses TYPE ALIASES (= transport.Request), this
// assertion compiles trivially today and will BREAK at compile time if either
// package redefines the type as a distinct named type — surfacing envelope
// drift immediately rather than at runtime.
//
// This is the compile-time test required by the envelope-contract acceptance criteria.
package pluginproxy

import (
	"testing"

	coretransport "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

// TestEnvelopeTypes_BridgeUsesSharedTransportLibrary asserts that the
// dispatch bridge's Request and Response types are exactly the types defined
// in core/plugin/transport (protocol_version "1.0", envelope.go). If the
// shared library's envelope shape changes after this task lands (e.g., a
// field is renamed, the alias chain is broken, or a new type is introduced),
// this test fails at compile time, surfacing the drift immediately.
func TestEnvelopeTypes_BridgeUsesSharedTransportLibrary(t *testing.T) {
	// Compile-time type identity assertion: plugin.Request must be assignable
	// to coretransport.Request without conversion. This is only true when
	// plugin.Request is a type alias of coretransport.Request (or identical).
	requireCoreRequest := func(coretransport.Request) {}
	requireCoreResponse := func(coretransport.Response) {}
	requireCoreRequest(plugin.Request{})
	requireCoreResponse(plugin.Response{})
	req := plugin.Request{}
	resp := plugin.Response{}

	// Runtime: verify the canonical type fields are present and accessible
	// through both alias paths, confirming no field drift has occurred.
	req.Type = coretransport.TypeRequest
	req.Component = "tools"
	req.Method = "handle"
	req.RequestID = "test-123"

	resp.Type = coretransport.TypeResponse
	resp.RequestID = req.RequestID

	if req.Component != "tools" {
		t.Errorf("Request.Component roundtrip failed: got %q", req.Component)
	}
	if resp.RequestID != req.RequestID {
		t.Errorf("Response.RequestID roundtrip failed: got %q", resp.RequestID)
	}
	_ = req
	_ = resp
}
