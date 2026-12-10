package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestRegisterOwned_DuplicateNameDifferentOwnerFails verifies that two
// plugins cannot both register the same tool name even when they are
// different owners. This is the invariant: one tool name → one owner.
func TestRegisterOwned_DuplicateNameDifferentOwnerFails(t *testing.T) {
	h := NewToolsHandler()

	noop := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return args, nil
	}
	if err := h.RegisterOwned("a", "tool", noop); err != nil {
		t.Fatalf("first RegisterOwned: %v", err)
	}
	err := h.RegisterOwned("b", "tool", noop)
	if err == nil {
		t.Fatal("expected duplicate registration to fail across owners")
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error should mention duplicate, got: %v", err)
	}
	if !strings.Contains(err.Error(), `"a"`) {
		t.Errorf("error should mention existing owner, got: %v", err)
	}
	if !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("error should mention new owner, got: %v", err)
	}
}

// TestV83RoutingContract_DuplicateToolNameRejected pins the routing contract:
// a tool name has exactly one owner at a time, so competing plugin
// registrations fail before any command can dispatch ambiguously.
func TestV83RoutingContract_DuplicateToolNameRejected(t *testing.T) {
	h := NewToolsHandler()
	noop := func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}

	if err := h.RegisterOwned("owner-a", "lookup", noop); err != nil {
		t.Fatalf("register owner-a lookup: %v", err)
	}
	err := h.RegisterOwned("owner-b", "lookup", noop)
	if err == nil {
		t.Fatal("expected duplicate tool-name registration to fail")
	}
	if !strings.Contains(err.Error(), "duplicate tool handler") {
		t.Fatalf("duplicate error should name the invariant, got: %v", err)
	}
}

// TestV83RoutingContract_OwnerSwitchRoutesNewInvocations models a mode flip:
// the old owner is unregistered, the new owner registers the same public tool
// name, and subsequent dispatches route to the new owner.
func TestV83RoutingContract_OwnerSwitchRoutesNewInvocations(t *testing.T) {
	h := NewToolsHandler()
	ownerHandler := func(owner string) ToolHandlerFunc {
		return func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"owner":"` + owner + `"}`), nil
		}
	}

	if err := h.RegisterOwned("owner-a", "lookup", ownerHandler("owner-a")); err != nil {
		t.Fatalf("register owner-a lookup: %v", err)
	}
	removed := h.UnregisterOwner("owner-a")
	if len(removed) != 1 || removed[0] != "lookup" {
		t.Fatalf("UnregisterOwner(owner-a) = %v, want [lookup]", removed)
	}
	if err := h.RegisterOwned("owner-b", "lookup", ownerHandler("owner-b")); err != nil {
		t.Fatalf("register owner-b lookup: %v", err)
	}

	params, _ := json.Marshal(toolInvocation{Tool: "lookup", Arguments: json.RawMessage(`{"action":"read"}`)})
	got, err := h.HandlerFunc()(context.Background(), params)
	if err != nil {
		t.Fatalf("dispatch after owner switch: %v", err)
	}
	if string(got) != `{"owner":"owner-b"}` {
		t.Fatalf("dispatch after owner switch = %s, want owner-b", string(got))
	}
	owner, ok := h.OwnerOf("lookup")
	if !ok || owner != "owner-b" {
		t.Fatalf("OwnerOf(lookup) = (%q,%v), want (owner-b,true)", owner, ok)
	}
}

// TestV83RoutingContract_ToolAbsentWhenOwnerDisabled pins the disabled-owner
// behavior: once an owner is removed, new invocations fail with a structured
// UNKNOWN_TOOL error instead of falling through to stale business logic.
func TestV83RoutingContract_ToolAbsentWhenOwnerDisabled(t *testing.T) {
	h := NewToolsHandler()
	if err := h.RegisterOwned("owner-a", "lookup", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}); err != nil {
		t.Fatalf("register owner-a lookup: %v", err)
	}
	h.UnregisterOwner("owner-a")

	params, _ := json.Marshal(toolInvocation{Tool: "lookup", Arguments: json.RawMessage(`{"action":"read"}`)})
	_, err := h.HandlerFunc()(context.Background(), params)
	if err == nil {
		t.Fatal("expected disabled owner tool to be absent")
	}
	protocolErr, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if protocolErr.Code != "UNKNOWN_TOOL" {
		t.Fatalf("error code = %q, want UNKNOWN_TOOL", protocolErr.Code)
	}
	if _, ok := protocolErr.Details["available_tools"].([]string); !ok {
		t.Fatalf("error details should include available_tools, got %#v", protocolErr.Details)
	}
	if protocolErr.Details["next_action"] == "" {
		t.Fatalf("error details should include next_action, got %#v", protocolErr.Details)
	}
}

// TestUnregisterOwner_RemovesOnlyOwnersTools verifies that UnregisterOwner
// scopes its removal to one owner: tools owned by other plugins remain
// callable.
func TestUnregisterOwner_RemovesOnlyOwnersTools(t *testing.T) {
	h := NewToolsHandler()
	tool1 := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"tool1"`), nil
	}
	tool2 := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"tool2"`), nil
	}

	if err := h.RegisterOwned("a", "tool1", tool1); err != nil {
		t.Fatalf("register tool1: %v", err)
	}
	if err := h.RegisterOwned("b", "tool2", tool2); err != nil {
		t.Fatalf("register tool2: %v", err)
	}

	removed := h.UnregisterOwner("a")
	if len(removed) != 1 || removed[0] != "tool1" {
		t.Errorf("UnregisterOwner returned %v, want [tool1]", removed)
	}

	if _, ok := h.OwnerOf("tool1"); ok {
		t.Error("tool1 should be unregistered")
	}
	owner, ok := h.OwnerOf("tool2")
	if !ok || owner != "b" {
		t.Errorf("tool2 OwnerOf = (%q,%v), want (b,true)", owner, ok)
	}

	// tool2 must still dispatch.
	handler := h.HandlerFunc()
	params, _ := json.Marshal(toolInvocation{Tool: "tool2"})
	result, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("dispatch tool2 after UnregisterOwner(a): %v", err)
	}
	if string(result) != `"tool2"` {
		t.Errorf("dispatch returned %s, want \"tool2\"", string(result))
	}

	// tool1 must report UNKNOWN_TOOL.
	params, _ = json.Marshal(toolInvocation{Tool: "tool1"})
	_, err = handler(context.Background(), params)
	if err == nil {
		t.Error("dispatch tool1 should fail after UnregisterOwner(a)")
	}
}

// TestReplaceOwned_AtomicSwap verifies new dispatches see the new handler
// after ReplaceOwned, and that the swap is restricted to the owner.
func TestReplaceOwned_AtomicSwap(t *testing.T) {
	h := NewToolsHandler()

	v1 := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"v1"`), nil
	}
	v2 := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"v2"`), nil
	}

	if err := h.RegisterOwned("a", "tool", v1); err != nil {
		t.Fatalf("register: %v", err)
	}

	// Replace must succeed for the same owner.
	if err := h.ReplaceOwned("a", "tool", v2); err != nil {
		t.Fatalf("ReplaceOwned: %v", err)
	}

	handler := h.HandlerFunc()
	params, _ := json.Marshal(toolInvocation{Tool: "tool"})
	result, err := handler(context.Background(), params)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	if string(result) != `"v2"` {
		t.Errorf("dispatch returned %s, want \"v2\"", string(result))
	}

	// Replace must fail when owner does not match.
	if err := h.ReplaceOwned("b", "tool", v1); err == nil {
		t.Error("ReplaceOwned should fail when owner differs")
	}

	// Replace must fail for unregistered tool.
	if err := h.ReplaceOwned("a", "missing", v1); err == nil {
		t.Error("ReplaceOwned should fail for unregistered tool")
	}
}

// TestRegisterOwned_OwnerOf_RoundTrip verifies OwnerOf returns the owner
// recorded at registration time.
func TestRegisterOwned_OwnerOf_RoundTrip(t *testing.T) {
	h := NewToolsHandler()
	noop := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	}
	if err := h.RegisterOwned("owner-a", "lookup", noop); err != nil {
		t.Fatalf("register: %v", err)
	}
	owner, ok := h.OwnerOf("lookup")
	if !ok {
		t.Fatal("OwnerOf reported unregistered for known tool")
	}
	if owner != "owner-a" {
		t.Errorf("owner = %q, want owner-a", owner)
	}

	// Unknown tool returns ("", false).
	if owner, ok := h.OwnerOf("nope"); ok || owner != "" {
		t.Errorf("OwnerOf(nope) = (%q,%v), want (\"\",false)", owner, ok)
	}
}

// TestRegisterOwned_LegacyRegisterShim verifies the no-owner Register shim
// still works (preserves existing tests / core registrations).
func TestRegisterOwned_LegacyRegisterShim(t *testing.T) {
	h := NewToolsHandler()
	noop := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	}
	if err := h.Register("core-tool", noop); err != nil {
		t.Fatalf("Register: %v", err)
	}
	owner, ok := h.OwnerOf("core-tool")
	if !ok {
		t.Fatal("Register-shim tool not found")
	}
	if owner != "" {
		t.Errorf("legacy Register should produce empty owner, got %q", owner)
	}
	// UnregisterOwner("") should drop the legacy registration.
	removed := h.UnregisterOwner("")
	if len(removed) != 1 || removed[0] != "core-tool" {
		t.Errorf("UnregisterOwner(\"\") = %v, want [core-tool]", removed)
	}
}

// TestRegisteredTools_Snapshot verifies RegisteredTools returns a sorted list.
func TestRegisteredTools_Snapshot(t *testing.T) {
	h := NewToolsHandler()
	noop := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return nil, nil
	}
	for _, name := range []string{"zebra", "alpha", "mike"} {
		if err := h.RegisterOwned("p", name, noop); err != nil {
			t.Fatalf("register %s: %v", name, err)
		}
	}
	got := h.RegisteredTools()
	want := []string{"alpha", "mike", "zebra"}
	if len(got) != len(want) {
		t.Fatalf("RegisteredTools = %v, want %v", got, want)
	}
	for i, name := range want {
		if got[i] != name {
			t.Errorf("RegisteredTools[%d] = %q, want %q", i, got[i], name)
		}
	}
}

// TestUnregisterOwner_PreservesInFlightInvocation verifies that a long-
// running invocation continues to execute on its captured handler closure
// even after UnregisterOwner has dropped the registration. This is the
// in-flight drain semantic for hot-reload: the swap is for NEW dispatches
// only.
func TestUnregisterOwner_PreservesInFlightInvocation(t *testing.T) {
	h := NewToolsHandler()

	gate := make(chan struct{})
	entered := make(chan struct{})

	slowHandler := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		close(entered) // signal that we are inside the handler closure
		<-gate         // hold the invocation open
		return json.RawMessage(`"slow-completed"`), nil
	}
	if err := h.RegisterOwned("a", "slow", slowHandler); err != nil {
		t.Fatalf("register slow: %v", err)
	}

	handler := h.HandlerFunc()
	params, _ := json.Marshal(toolInvocation{Tool: "slow"})

	resultCh := make(chan struct {
		result json.RawMessage
		err    error
	}, 1)
	go func() {
		r, err := handler(context.Background(), params)
		resultCh <- struct {
			result json.RawMessage
			err    error
		}{r, err}
	}()

	// Wait for the dispatch goroutine to actually enter the handler (so the
	// closure has been captured under the read lock and released).
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight handler never entered")
	}

	// Now drop the registration.
	removed := h.UnregisterOwner("a")
	if len(removed) != 1 {
		t.Errorf("UnregisterOwner removed %v, want one entry", removed)
	}

	// New dispatches must fail.
	newParams, _ := json.Marshal(toolInvocation{Tool: "slow"})
	if _, err := handler(context.Background(), newParams); err == nil {
		t.Error("new dispatch after UnregisterOwner should fail")
	}

	// Let the in-flight handler continue and confirm it completes successfully on
	// the captured closure even though the registration is gone.
	close(gate)
	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Errorf("in-flight invocation errored: %v", res.err)
		}
		if string(res.result) != `"slow-completed"` {
			t.Errorf("in-flight result = %s, want \"slow-completed\"", string(res.result))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight invocation did not complete")
	}
}

// TestOwnedSwap_RaceFree exercises concurrent register/unregister/dispatch to
// catch missing locking. Run with -race for full coverage.
func TestOwnedSwap_RaceFree(t *testing.T) {
	h := NewToolsHandler()
	noop := func(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
		return args, nil
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		toggle := false
		for {
			select {
			case <-stop:
				return
			default:
			}
			if toggle {
				h.UnregisterOwner("p")
			} else {
				_ = h.RegisterOwned("p", "tool", noop)
			}
			toggle = !toggle
		}
	}()

	handler := h.HandlerFunc()
	params, _ := json.Marshal(toolInvocation{Tool: "tool"})

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = handler(context.Background(), params)
		}
	}()

	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
}
