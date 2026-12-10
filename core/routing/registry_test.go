package routing

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func nopDispatcher(_ context.Context, _ Invocation) (json.RawMessage, error) {
	return nil, nil
}

func TestRegister_DuplicateErrors(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "x", Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("first Register: %v", err)
	}
	err := r.Register(Route{Name: "x", Dispatcher: nopDispatcher})
	if err == nil {
		t.Fatal("expected duplicate Register to error")
	}
	if !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("error %q must mention 'duplicate'", err.Error())
	}
}

func TestRegister_EmptyNameErrors(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Dispatcher: nopDispatcher}); err == nil {
		t.Fatal("expected empty-name Register to error")
	}
}

func TestRegister_NilDispatcherErrors(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "x"}); err == nil {
		t.Fatal("expected nil-dispatcher Register to error")
	}
}

// TestRegister_ParsesSchemaEagerly verifies the design's Register-time schema
// validation: a malformed Schema fails Register, not Dispatch. This makes
// misconfigured plugins crash at startup instead of on the user's first call.
func TestRegister_ParsesSchemaEagerly(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name:       "bad-schema",
		Schema:     SchemaSource([]byte("not a schema")),
		Dispatcher: nopDispatcher,
	})
	if err == nil {
		t.Fatal("expected Register to fail on malformed schema")
	}
}

func TestRegister_ValidSchemaSucceeds(t *testing.T) {
	r := NewRouteRegistry()
	err := r.Register(Route{
		Name:       "projects",
		Schema:     fixtureBasicOneOf,
		Dispatcher: nopDispatcher,
	})
	if err != nil {
		t.Fatalf("Register with valid schema: %v", err)
	}
	reg, ok := r.Lookup("projects")
	if !ok {
		t.Fatal("Lookup after Register: not found")
	}
	if reg.Flattened == nil {
		t.Fatal("Flattened is nil after successful Register; expected eager parse")
	}
	if len(reg.Flattened.Actions) == 0 {
		t.Error("Flattened.Actions is empty; eager parse should populate it")
	}
}

func TestReplaceOwned_OwnerMismatchErrors(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{Name: "x", Owner: "alice", Dispatcher: nopDispatcher}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	err := r.ReplaceOwned("bob", Route{Name: "x", Dispatcher: nopDispatcher})
	if err == nil {
		t.Fatal("expected owner-mismatch ReplaceOwned to error")
	}
	if !strings.Contains(err.Error(), "owner mismatch") {
		t.Errorf("error %q must mention 'owner mismatch'", err.Error())
	}
}

func TestReplaceOwned_UnknownToolErrors(t *testing.T) {
	r := NewRouteRegistry()
	err := r.ReplaceOwned("alice", Route{Name: "nope", Dispatcher: nopDispatcher})
	if err == nil {
		t.Fatal("expected ReplaceOwned of unknown tool to error")
	}
}

func TestReplaceOwned_SwapsDispatcher(t *testing.T) {
	r := NewRouteRegistry()
	if err := r.Register(Route{
		Name: "x", Owner: "alice",
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return json.RawMessage(`"v1"`), nil
		},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	err := r.ReplaceOwned("alice", Route{
		Name: "x",
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return json.RawMessage(`"v2"`), nil
		},
	})
	if err != nil {
		t.Fatalf("ReplaceOwned: %v", err)
	}

	params := wireParams(t, "x", map[string]any{"action": "list"})
	got, err := r.Dispatch(context.Background(), params)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if string(got) != `"v2"` {
		t.Errorf("Dispatch returned %q, want v2 (post-replace)", string(got))
	}
}

func TestUnregisterOwner_RemovesOnlyMatching_Sorted(t *testing.T) {
	r := NewRouteRegistry()
	for _, spec := range []struct{ name, owner string }{
		{"alpha", "alice"},
		{"beta", "alice"},
		{"gamma", "bob"},
	} {
		if err := r.Register(Route{Name: spec.name, Owner: spec.owner, Dispatcher: nopDispatcher}); err != nil {
			t.Fatalf("Register %s: %v", spec.name, err)
		}
	}

	removed := r.UnregisterOwner("alice")
	if !reflect.DeepEqual(removed, []string{"alpha", "beta"}) {
		t.Errorf("removed = %v, want [alpha beta] sorted", removed)
	}
	// gamma must survive.
	if _, ok := r.Lookup("gamma"); !ok {
		t.Error("Lookup(gamma) after UnregisterOwner(alice) failed; should survive")
	}
}

func TestTools_SortedSnapshot(t *testing.T) {
	r := NewRouteRegistry()
	for _, name := range []string{"zeta", "alpha", "mu"} {
		if err := r.Register(Route{Name: name, Dispatcher: nopDispatcher}); err != nil {
			t.Fatalf("Register %s: %v", name, err)
		}
	}
	got := r.Tools()
	if len(got) != 3 {
		t.Fatalf("Tools() returned %d entries, want 3", len(got))
	}
	if got[0].Route.Name != "alpha" || got[1].Route.Name != "mu" || got[2].Route.Name != "zeta" {
		t.Errorf("Tools() order = [%s %s %s], want [alpha mu zeta]",
			got[0].Route.Name, got[1].Route.Name, got[2].Route.Name)
	}
}

// TestDispatch_DuringReplaceOwned_InFlightCallCompletesOnOldClosure
// regression-protects the ownership-swap semantic: a dispatch that has
// already snapshotted the Route under the read lock continues on the old
// closure, while NEW dispatches see the new closure.
//
// This test mirrors the canonical pattern in
// internal/plugin/tools_handler_owned_test.go.
//
// Synchronization: v1 signals "I'm running" by closing `entered`, then waits
// on `release` before returning. ReplaceOwned runs only after `entered` is
// closed (so we KNOW the snapshot has happened). Then `release` is closed and
// the v1 invocation completes on its original closure.
func TestDispatch_DuringReplaceOwned_InFlightCallCompletesOnOldClosure(t *testing.T) {
	r := NewRouteRegistry()

	entered := make(chan struct{})
	release := make(chan struct{})

	v1 := func(_ context.Context, _ Invocation) (json.RawMessage, error) {
		close(entered)
		<-release
		return json.RawMessage(`"v1"`), nil
	}
	v2 := func(_ context.Context, _ Invocation) (json.RawMessage, error) {
		return json.RawMessage(`"v2"`), nil
	}

	if err := r.Register(Route{Name: "x", Owner: "alice", Dispatcher: v1}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	type result struct {
		body json.RawMessage
		err  error
	}
	done := make(chan result, 1)
	params := wireParams(t, "x", map[string]any{"action": "list"})
	go func() {
		body, err := r.Dispatch(context.Background(), params)
		done <- result{body, err}
	}()

	// Wait until v1 has been entered — proves the snapshot happened.
	<-entered

	// Mid-flight, swap v1 -> v2.
	if err := r.ReplaceOwned("alice", Route{Name: "x", Owner: "alice", Dispatcher: v2}); err != nil {
		t.Fatalf("ReplaceOwned: %v", err)
	}

	// Release the v1 goroutine.
	close(release)
	v1res := <-done
	if v1res.err != nil {
		t.Fatalf("v1 dispatch error: %v", v1res.err)
	}
	if string(v1res.body) != `"v1"` {
		t.Errorf("in-flight dispatch result = %q, want v1 (must complete on old closure)", string(v1res.body))
	}

	// Subsequent dispatch lands on v2.
	body, err := r.Dispatch(context.Background(), params)
	if err != nil {
		t.Fatalf("post-replace dispatch: %v", err)
	}
	if string(body) != `"v2"` {
		t.Errorf("post-replace dispatch result = %q, want v2", string(body))
	}
}

// TestConcurrentRegisterDispatch is a smoke test for the mutex layout: many
// concurrent Register + Dispatch operations should produce no races and no
// inconsistent state. Run with `-race` to actually exercise.
func TestConcurrentRegisterDispatch(t *testing.T) {
	r := NewRouteRegistry()
	const N = 50
	var wg sync.WaitGroup
	wg.Add(N * 2)

	for i := 0; i < N; i++ {
		name := nthName(i)
		go func() {
			defer wg.Done()
			_ = r.Register(Route{Name: name, Dispatcher: nopDispatcher})
		}()
		go func() {
			defer wg.Done()
			params := wireParams(t, name, map[string]any{"action": "list"})
			_, _ = r.Dispatch(context.Background(), params)
		}()
	}
	wg.Wait()

	// Tools() must return a sorted, deduplicated snapshot.
	tools := r.Tools()
	for i := 1; i < len(tools); i++ {
		if tools[i-1].Route.Name >= tools[i].Route.Name {
			t.Errorf("Tools() not sorted at index %d: %q >= %q", i, tools[i-1].Route.Name, tools[i].Route.Name)
		}
	}
}

func nthName(i int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz"
	out := make([]byte, 0, 4)
	for {
		out = append(out, letters[i%26])
		i /= 26
		if i == 0 {
			break
		}
	}
	// Reverse for readability (test doesn't care about ordering of bytes
	// within the name, only that names are unique per `i`).
	for j, k := 0, len(out)-1; j < k; j, k = j+1, k-1 {
		out[j], out[k] = out[k], out[j]
	}
	return string(out)
}
