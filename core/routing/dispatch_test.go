package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin"
)

// wireParams marshals an {tool, arguments} invocation envelope for tests.
func wireParams(t *testing.T, tool string, args map[string]any) json.RawMessage {
	t.Helper()
	argsRaw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal args: %v", err)
	}
	envRaw, err := json.Marshal(map[string]any{"tool": tool, "arguments": json.RawMessage(argsRaw)})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return envRaw
}

// mustProtocolError asserts err is a *plugin.ProtocolError and returns it.
// Every error path of Dispatch must return this type — that IS the OODA
// error shape acceptance criterion.
func mustProtocolError(t *testing.T, err error) *plugin.ProtocolError {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	pe, ok := err.(*plugin.ProtocolError)
	if !ok {
		t.Fatalf("expected *plugin.ProtocolError, got %T: %v", err, err)
	}
	return pe
}

// echoDispatcher returns arguments unchanged. Used by happy-path tests.
func echoDispatcher(_ context.Context, inv Invocation) (json.RawMessage, error) {
	return inv.Arguments, nil
}

func registryWithEchoRoute(t *testing.T) *RouteRegistry {
	t.Helper()
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "echo", Dispatcher: echoDispatcher}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return r
}

func TestDispatch_InvalidJSON(t *testing.T) {
	r := registryWithEchoRoute(t)
	_, err := r.Dispatch(context.Background(), json.RawMessage("{ not json"))
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
}

func TestDispatch_EmptyParams(t *testing.T) {
	r := registryWithEchoRoute(t)
	_, err := r.Dispatch(context.Background(), nil)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
}

func TestDispatch_MissingTool(t *testing.T) {
	r := registryWithEchoRoute(t)
	params, _ := json.Marshal(map[string]any{"arguments": map[string]any{"action": "list"}})
	_, err := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
	if !strings.Contains(pe.Message, "tool") {
		t.Errorf("Message = %q, want it to name the missing field", pe.Message)
	}
}

// TestDispatch_UnknownTool regression-protects the OODA-friendly "available
// list" the cloud handler.go comment explicitly preserves. The sorted tool
// list MUST appear in the Message so the caller can recover.
func TestDispatch_UnknownTool(t *testing.T) {
	r := NewRouteRegistry()
	for _, name := range []string{"zeta", "alpha", "mu"} {
		if err := r.Register(Route{Name: name, Dispatcher: echoDispatcher}); err != nil {
			t.Fatalf("Register %s: %v", name, err)
		}
	}

	params := wireParams(t, "nonexistent", map[string]any{"action": "list"})
	_, err := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeUnknownTool {
		t.Errorf("Code = %q, want %q", pe.Code, CodeUnknownTool)
	}
	// The available-list must be sorted: alpha, mu, zeta.
	if !strings.Contains(pe.Message, "alpha") || !strings.Contains(pe.Message, "mu") || !strings.Contains(pe.Message, "zeta") {
		t.Errorf("Message = %q, want it to include all three registered tools", pe.Message)
	}
	idxAlpha := strings.Index(pe.Message, "alpha")
	idxMu := strings.Index(pe.Message, "mu")
	idxZeta := strings.Index(pe.Message, "zeta")
	if idxAlpha >= idxMu || idxMu >= idxZeta {
		t.Errorf("available list in Message %q is not sorted (alpha<mu<zeta)", pe.Message)
	}
}

func TestDispatch_MissingAction(t *testing.T) {
	r := registryWithEchoRoute(t)
	// No "action" key in arguments.
	params := wireParams(t, "echo", map[string]any{"foo": "bar"})
	_, err := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
	if !strings.Contains(pe.Message, "action") {
		t.Errorf("Message = %q, want it to name 'action'", pe.Message)
	}
}

func TestDispatch_EmptyAction(t *testing.T) {
	r := registryWithEchoRoute(t)
	params := wireParams(t, "echo", map[string]any{"action": ""})
	_, err := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
}

func TestDispatch_NonStringAction(t *testing.T) {
	r := registryWithEchoRoute(t)
	params := wireParams(t, "echo", map[string]any{"action": 42})
	_, err := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, err)
	if pe.Code != CodeInvalidParams {
		t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
	}
}

// TestDispatch_PassThroughProtocolError is the load-bearing OODA round-trip
// proof: a Dispatcher that returns *plugin.ProtocolError must have that EXACT
// pointer (same Code, Message, AND Details map) returned by Dispatch. Wrapping
// would lose plugin-specific codes like RATE_LIMIT and AUTH_REQUIRED.
func TestDispatch_PassThroughProtocolError(t *testing.T) {
	want := &plugin.ProtocolError{
		Code:    "RATE_LIMIT",
		Message: "slow down",
		Details: map[string]any{"retry_after": 30},
	}
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name: "rate-limited",
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return nil, want
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "rate-limited", map[string]any{"action": "list"})
	_, gotErr := r.Dispatch(context.Background(), params)
	if gotErr != want {
		// Pointer-equality is the strongest assertion. errors.Is would
		// accept a wrapper; we explicitly forbid wrapping here.
		t.Fatalf("Dispatch returned %v (%T), want the exact ProtocolError pointer", gotErr, gotErr)
	}
	gotPE, ok := gotErr.(*plugin.ProtocolError)
	if !ok {
		t.Fatalf("Dispatch returned %T, want *plugin.ProtocolError", gotErr)
	}
	if gotPE.Code != "RATE_LIMIT" {
		t.Errorf("Code = %q, want RATE_LIMIT", gotPE.Code)
	}
	if gotPE.Details["retry_after"] != 30 {
		t.Errorf("Details[retry_after] = %v, want 30 — Details map must round-trip intact", gotPE.Details["retry_after"])
	}
}

// TestDispatch_WrapsPlainError documents the wrap path: a Dispatcher that
// returns a plain error must surface as CodeToolError, with the tool name
// and the underlying message visible in the wrap's Message.
func TestDispatch_WrapsPlainError(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name: "boomtown",
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return nil, errors.New("boom")
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "boomtown", map[string]any{"action": "list"})
	_, gotErr := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, gotErr)
	if pe.Code != CodeToolError {
		t.Errorf("Code = %q, want %q", pe.Code, CodeToolError)
	}
	if !strings.Contains(pe.Message, "boomtown") {
		t.Errorf("Message = %q, want it to name the tool", pe.Message)
	}
	if !strings.Contains(pe.Message, "boom") {
		t.Errorf("Message = %q, want it to surface the underlying error text", pe.Message)
	}
}

// TestDispatch_NilResultEncodesAsJSONNull documents the delete-action shape:
// a Dispatcher returning (nil, nil) must produce json.RawMessage("null"), not
// an empty body.
func TestDispatch_NilResultEncodesAsJSONNull(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name: "deleter",
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "deleter", map[string]any{"action": "delete"})
	got, err := r.Dispatch(context.Background(), params)
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if string(got) != "null" {
		t.Errorf("Dispatch returned %q, want %q for nil-result encoding", string(got), "null")
	}
}

// TestDispatch_UnknownVerb_WhenVerbsDeclared exercises the new
// verb-validation path. A Route that declares Verbs:[VerbList] must reject
// action="create" with CodeUnknownVerb and the allowed-verbs hint.
func TestDispatch_UnknownVerb_WhenVerbsDeclared(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name:       "lister",
		Verbs:      []Verb{VerbList},
		Dispatcher: echoDispatcher,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "lister", map[string]any{"action": "create"})
	_, gotErr := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, gotErr)
	if pe.Code != CodeUnknownVerb {
		t.Errorf("Code = %q, want %q", pe.Code, CodeUnknownVerb)
	}
	if !strings.Contains(pe.Message, "list") {
		t.Errorf("Message = %q, want it to name the allowed verb 'list'", pe.Message)
	}
}

// TestDispatch_UnknownVerb_NotEmittedWhenVerbsEmpty documents the backwards-
// compatible default: a Route with no declared Verbs accepts any action.
// Today's tools all rely on this (they validate actions internally).
func TestDispatch_UnknownVerb_NotEmittedWhenVerbsEmpty(t *testing.T) {
	r := registryWithEchoRoute(t)
	// No Verbs declared on the "echo" Route.
	params := wireParams(t, "echo", map[string]any{"action": "anything"})
	got, err := r.Dispatch(context.Background(), params)
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if !strings.Contains(string(got), "anything") {
		t.Errorf("echoed result %q does not contain the dispatched action", string(got))
	}
}

// TestDispatch_VerbActionEscapeHatch confirms a Route that declares
// VerbAction accepts any non-CRUD action string while still rejecting
// out-of-band CRUD verbs.
func TestDispatch_VerbActionEscapeHatch(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name:       "actor",
		Verbs:      []Verb{VerbAction},
		Dispatcher: echoDispatcher,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Non-CRUD action is accepted via VerbAction.
	params := wireParams(t, "actor", map[string]any{"action": "claim"})
	if _, err := r.Dispatch(context.Background(), params); err != nil {
		t.Errorf("expected VerbAction to accept 'claim'; got %v", err)
	}

	// CRUD action without VerbCreate in the declared set is rejected.
	params = wireParams(t, "actor", map[string]any{"action": "create"})
	_, gotErr := r.Dispatch(context.Background(), params)
	pe := mustProtocolError(t, gotErr)
	if pe.Code != CodeUnknownVerb {
		t.Errorf("Code = %q, want %q (CRUD verb not covered by VerbAction)", pe.Code, CodeUnknownVerb)
	}
}

// TestDispatch_InvocationCarriesAction asserts the Dispatcher receives the
// concrete action string and the original raw arguments unchanged. This is
// what allows existing tools (whose dispatch switches on action) to migrate
// onto the contract without rewriting their internal table.
func TestDispatch_InvocationCarriesAction(t *testing.T) {
	r := NewRouteRegistry()
	var seen Invocation
	err := r.Register(Route{
		Name: "spy",
		Dispatcher: func(_ context.Context, inv Invocation) (json.RawMessage, error) {
			seen = inv
			return json.RawMessage(`{"ok":true}`), nil
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "spy", map[string]any{"action": "list", "limit": 10})
	if _, err := r.Dispatch(context.Background(), params); err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if seen.Tool != "spy" {
		t.Errorf("Invocation.Tool = %q, want spy", seen.Tool)
	}
	if seen.Action != "list" {
		t.Errorf("Invocation.Action = %q, want list", seen.Action)
	}
	// Action stays in the Arguments — Dispatchers ported from existing
	// handlers expect to see it there.
	var args map[string]any
	if err := json.Unmarshal(seen.Arguments, &args); err != nil {
		t.Fatalf("unmarshal Arguments: %v", err)
	}
	if args["action"] != "list" {
		t.Errorf("Invocation.Arguments[action] = %v, want list", args["action"])
	}
}

// TestDispatch_NonStringActionKinds locks the action-extraction error behavior
// across every non-string JSON kind. After the targeted-extraction refactor
// (extractAction no longer builds a map[string]any) the previously-untested
// `null`, object, and array forms must STILL be rejected as "not a string"
// rather than mistaken for a missing key or panicking. This is the regression
// guard for the behavior-preservation acceptance criterion.
func TestDispatch_NonStringActionKinds(t *testing.T) {
	r := registryWithEchoRoute(t)
	cases := []struct {
		name   string
		action any
	}{
		{"number", 42},
		{"float", 3.14},
		{"bool", true},
		{"null", nil},
		{"object", map[string]any{"k": "v"}},
		{"array", []any{1, 2, 3}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			params := wireParams(t, "echo", map[string]any{"action": c.action})
			_, err := r.Dispatch(context.Background(), params)
			pe := mustProtocolError(t, err)
			if pe.Code != CodeInvalidParams {
				t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
			}
			if !strings.Contains(pe.Message, "action") || !strings.Contains(pe.Message, "string") {
				t.Errorf("Message = %q, want it to name 'action' must be a 'string'", pe.Message)
			}
		})
	}
}

// TestDispatch_ActionKeyIsCaseSensitive guards against the case-insensitive
// struct-field-matching trap: encoding/json matches struct tags case-insensitively,
// so a `struct{Action}` decode would wrongly accept `Action`/`ACTION` keys that
// the legacy case-sensitive map["action"] lookup treated as MISSING. The
// extractor must only honor the exact lowercase "action" key.
func TestDispatch_ActionKeyIsCaseSensitive(t *testing.T) {
	r := registryWithEchoRoute(t)
	for _, key := range []string{"Action", "ACTION", "aCtIoN"} {
		t.Run(key, func(t *testing.T) {
			params := wireParams(t, "echo", map[string]any{key: "list"})
			_, err := r.Dispatch(context.Background(), params)
			pe := mustProtocolError(t, err)
			if pe.Code != CodeInvalidParams {
				t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
			}
			// A case alias is refused before selecting a canonical action.
			if !strings.Contains(pe.Message, "strict-json-v1") || !strings.Contains(pe.Message, "field_case") {
				t.Errorf("Message = %q, want strict field-case refusal for key %q", pe.Message, key)
			}
		})
	}
}

// TestDispatch_MalformedArguments verifies that a structurally invalid
// arguments payload is still rejected at extraction time with a parse error,
// exactly as the legacy map[string]any unmarshal did. A non-object arguments
// value (string / array) must also fail rather than be silently accepted.
func TestDispatch_MalformedArguments(t *testing.T) {
	r := registryWithEchoRoute(t)
	// Build envelopes as raw bytes: a structurally-invalid arguments fragment
	// cannot be round-tripped through json.Marshal, so we splice it in directly.
	cases := map[string]json.RawMessage{
		"truncated object": json.RawMessage(`{"tool":"echo","arguments":{"action": "li`),
		"string arguments": json.RawMessage(`{"tool":"echo","arguments":"not-an-object"}`),
		"array arguments":  json.RawMessage(`{"tool":"echo","arguments":[1,2,3]}`),
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			_, derr := r.Dispatch(context.Background(), env)
			pe := mustProtocolError(t, derr)
			if pe.Code != CodeInvalidParams {
				t.Errorf("Code = %q, want %q", pe.Code, CodeInvalidParams)
			}
		})
	}
}

// BenchmarkDispatch_LargePayload measures the per-Dispatch allocation cost on a
// large arguments payload. Run with -benchmem; the targeted extractAction
// (struct decode of only the "action" key) allocates far less than the prior
// full map[string]any unmarshal because it never boxes the unrelated keys.
//
// To compare against the legacy implementation, stash the old map-based body
// and run `go test -run=^$ -bench=BenchmarkDispatch_LargePayload -benchmem`
// before/after; allocs/op drops substantially.
func BenchmarkDispatch_LargePayload(b *testing.B) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "echo", Dispatcher: echoDispatcher}); err != nil {
		b.Fatalf("Register: %v", err)
	}
	// Build the payload once outside the timed loop.
	m := map[string]any{"action": "create"}
	for i := 0; i < 100; i++ {
		m[fmt.Sprintf("field_%d", i)] = map[string]any{
			"s": "some string value that takes a bit of space",
			"n": i,
			"a": []any{i, i + 1, i + 2},
		}
	}
	argsRaw, err := json.Marshal(m)
	if err != nil {
		b.Fatalf("marshal args: %v", err)
	}
	envRaw, err := json.Marshal(map[string]any{"tool": "echo", "arguments": json.RawMessage(argsRaw)})
	if err != nil {
		b.Fatalf("marshal envelope: %v", err)
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.Dispatch(ctx, envRaw); err != nil {
			b.Fatalf("Dispatch: %v", err)
		}
	}
}
