package routing

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/core/plugin"
)

// Dispatch decodes a {tool, arguments} envelope, looks up the Route,
// validates the action and verb, and forwards to the Dispatcher.
//
// All errors returned by Dispatch are *core/plugin.ProtocolError values with a
// stable Code (CodeInvalidParams / CodeUnknownTool / CodeUnknownVerb /
// CodeToolError) so the OODA error shape round-trips end-to-end. Dispatcher
// errors that are already *plugin.ProtocolError pass through unchanged so
// plugin-specific codes survive the registry boundary.
//
// A Dispatcher returning (nil, nil) maps to a json.RawMessage of "null"
// rather than an empty body — delete-style actions rely on this.
func (r *RouteRegistry) Dispatch(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	// 1. Decode the wire envelope.
	if len(params) == 0 {
		return nil, errInvalidParams("invocation params are empty")
	}
	var env wireInvocation
	if err := jsonstrict.Decode(params, &env, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, strictInvocationError("failed to parse invocation envelope", err)
	}
	if env.Tool == "" {
		return nil, errInvalidParams("tool name is required")
	}

	// 2. Extract and validate the action from the arguments. Empty arguments
	// are valid (some list actions take no parameters); a missing "action" key
	// is not. We decode ONLY the "action" key into a json.RawMessage rather
	// than materializing the entire arguments object into a map[string]any —
	// large payloads would otherwise pay to box and allocate every key/value
	// just to read one string. The struct decode still tokenizes the whole
	// object (so malformed JSON is still rejected here, identically) but skips
	// allocating values for the keys we don't care about.
	action, err := extractAction(env.Arguments)
	if err != nil {
		return nil, err
	}

	// 3. Snapshot the Route under the read lock, then release before verb
	// validation and dispatcher invocation. UnregisterOwner / ReplaceOwned
	// that happens after this point does not affect this invocation.
	reg, names, ok := r.snapshotRoute(env.Tool)
	if !ok {
		return nil, errUnknownTool(env.Tool, names)
	}

	// 4. Verb validation. Routes that did not declare a Verbs set accept
	// any action — this is the backwards-compatible default.
	if len(reg.Route.Verbs) > 0 && !routeAcceptsAction(reg.Route, action) {
		return nil, errUnknownVerb(env.Tool, action, reg.Route.Verbs)
	}

	// 5. Invoke the dispatcher.
	result, err := reg.Route.Dispatcher(ctx, Invocation{
		Tool:      env.Tool,
		Action:    action,
		Arguments: env.Arguments,
	})
	if err != nil {
		// ProtocolError passes through unchanged so plugin-specific Codes
		// (RATE_LIMIT, AUTH_REQUIRED, …) survive the registry boundary.
		if pe, ok := err.(*plugin.ProtocolError); ok {
			return nil, pe
		}
		return nil, errToolError(env.Tool, err)
	}

	if result == nil {
		return json.RawMessage("null"), nil
	}
	return result, nil
}

// extractAction reads the "action" string out of the raw arguments without
// recursively materializing the full payload into a map[string]any. It decodes
// into a map[string]json.RawMessage: top-level keys are parsed (so the lookup is
// CASE-SENSITIVE and last-wins on duplicate keys, exactly like the legacy
// map[string]any path) but each value is left as raw bytes, so nested objects
// and arrays are never boxed into Go values. Only the single "action" fragment
// is decoded further.
//
// A struct{Action} decode was rejected here: encoding/json matches struct field
// tags CASE-INSENSITIVELY, which would accept `{"Action": ...}` / `{"ACTION":
// ...}` that the original case-sensitive map lookup treated as a missing key.
//
// It preserves the exact error semantics of the previous implementation:
//
//   - malformed arguments JSON              -> "failed to parse arguments"
//   - missing "action" key (incl. empty {}) -> `missing required argument "action"`
//   - "action" present but not a JSON string (null, number, bool, object,
//     array)                                -> `"action" must be a string, got <type>`
//   - "action" is the empty string          -> `"action" must not be empty`
func extractAction(arguments json.RawMessage) (string, error) {
	var top map[string]json.RawMessage
	if len(arguments) > 0 {
		var err error
		top, err = jsonstrict.Object(arguments, []string{"action"}, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
		if err != nil {
			return "", strictInvocationError("failed to parse arguments", err)
		}
	}
	// Case-sensitive lookup of the exact "action" key. ok distinguishes an
	// absent key from a present one (including the literal JSON null), so
	// `{"action": null}` is classed as "present but not a string" rather than
	// "missing" — matching the legacy map[string]any path.
	raw, ok := top["action"]
	if !ok {
		return "", errInvalidParams(`missing required argument "action"`)
	}

	// json.Unmarshal of a literal `null` into a string is a silent no-op (it
	// leaves the destination at its zero value and returns no error), so it
	// would masquerade as an empty string. Classify the raw fragment up front
	// to reject every non-string kind — the legacy path classed a null/number/
	// bool/object/array `action` as "must be a string, got <type>".
	kind := jsonKind(raw)
	if kind != "string" {
		return "", errInvalidParamsf(`"action" must be a string, got %s`, kind)
	}

	var action string
	if err := json.Unmarshal(raw, &action); err != nil {
		// Defensive: a value that opened with a quote but is not a valid JSON
		// string (e.g. a bad escape). Still a CodeInvalidParams class error.
		return "", errInvalidParamsf(`"action" must be a string, got %s`, kind)
	}
	if action == "" {
		return "", errInvalidParams(`"action" must not be empty`)
	}
	return action, nil
}

// jsonKind reports a human-readable kind for a raw JSON fragment, used only for
// the non-string "action" error message.
func jsonKind(raw json.RawMessage) string {
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\n', '\r':
			continue
		case '{':
			return "object"
		case '[':
			return "array"
		case '"':
			return "string"
		case 't', 'f':
			return "bool"
		case 'n':
			return "null"
		default:
			return "number"
		}
	}
	return "null"
}

func strictInvocationError(context string, err error) *plugin.ProtocolError {
	pe := errInvalidParamsf("%s: %v", context, err)
	pe.Details = map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule}
	return pe
}
