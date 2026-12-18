package daemonproto

import (
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/plugin/transport"
)

// DecodeParams unmarshals a daemon-method params payload into out.
//
// Empty or JSON-null params are a no-op success: some methods carry no params
// (heartbeat/lease), and handlers that do require params validate the zero
// value downstream. A parse failure returns an INVALID_PARAMS protocol error
// whose message is "parse <what> params: <err>" — `what` preserves the
// per-cluster prefix ("worker", "retry", "prompt") the handlers have always
// emitted. Strict refusals additionally identify the required coordinated upgrade.
func DecodeParams(params json.RawMessage, out any, what string) error {
	if len(params) == 0 || string(params) == "null" {
		return nil
	}
	if err := jsonstrict.Decode(params, out, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		pe := ErrorWithKind(CodeInvalidParams, fmt.Sprintf("parse %s params: %v", what, err), "strict_json_upgrade_required")
		if strict, ok := err.(*jsonstrict.Error); ok {
			pe.Details["rule"] = strict.Rule
		}
		return pe
	}
	if validator, ok := out.(interface{ ValidateRaw(json.RawMessage) error }); ok {
		if err := validator.ValidateRaw(params); err != nil {
			return Error(CodeInvalidParams, fmt.Sprintf("validate %s params: %v", what, err))
		}
	}
	return ValidateWorkerRunJSON(params, what == "worker")
}

// DecodeDaemonResponse checks a routed response and preserves its error or result.
func DecodeDaemonResponse(method string, response *transport.Response) (json.RawMessage, error) {
	if response == nil {
		return nil, ErrorWithKind(CodeInternal, fmt.Sprintf("daemon plugin %s returned nil response", method), ErrorKindNilDaemonResponse)
	}
	if response.Error != nil {
		return nil, response.Error
	}
	return response.Result, nil
}
