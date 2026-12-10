package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
)

// fakeQuestRouter records routed requests and lets a test control which
// component (if any) advertises the quest:activity-sink capability, plus the
// response returned by RouteComponent.
type fakeQuestRouter struct {
	mu sync.Mutex
	// sinkComponent is the component name returned for a capability lookup; an
	// empty value means no component advertises the capability.
	sinkComponent string
	// capRequested records the capability the firer resolved against, so tests
	// can assert the firer discovers by capability (not a hardcoded name).
	capRequested string
	routed       []*plugin.Request
	resp         *plugin.Response
	err          error
	called       chan struct{}
}

func newFakeQuestRouter(sinkComponent string) *fakeQuestRouter {
	return &fakeQuestRouter{sinkComponent: sinkComponent, called: make(chan struct{}, 4)}
}

func (f *fakeQuestRouter) ComponentForCapability(capability string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capRequested = capability
	if f.sinkComponent == "" {
		return "", false
	}
	return f.sinkComponent, true
}

func (f *fakeQuestRouter) RouteComponent(_ context.Context, component string, req *plugin.Request) (*plugin.Response, error) {
	f.mu.Lock()
	req.Component = component
	f.routed = append(f.routed, req)
	resp, err := f.resp, f.err
	f.mu.Unlock()
	f.called <- struct{}{}
	if resp == nil && err == nil {
		resp = &plugin.Response{}
	}
	return resp, err
}

func (f *fakeQuestRouter) requestedCapability() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capRequested
}

func (f *fakeQuestRouter) routedRequests() []*plugin.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]*plugin.Request, len(f.routed))
	copy(out, f.routed)
	return out
}

func (f *fakeQuestRouter) waitForCall(t *testing.T) {
	t.Helper()
	select {
	case <-f.called:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RouteComponent to be called")
	}
}

// TestRouterQuestFirer_FiresToCapabilityDiscoveredSink asserts the firer routes
// a QuestEvent to whatever component advertises quest:activity-sink (here,
// "quest_events") — not a hardcoded "quest" fire target.
func TestRouterQuestFirer_FiresToCapabilityDiscoveredSink(t *testing.T) {
	router := newFakeQuestRouter("quest_events")
	firer := NewRouterQuestFirer(router)

	firer.Fire(QuestEvent{
		Action:     "new",
		QuestTitle: "Title",
		QuestID:    "q-1",
		Summary:    "sum",
		StrandID:   "s-1",
	})

	router.waitForCall(t)

	if got := router.requestedCapability(); got != "quest:activity-sink" {
		t.Fatalf("firer must resolve the sink via quest:activity-sink capability, got %q", got)
	}

	reqs := router.routedRequests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 routed request, got %d", len(reqs))
	}
	req := reqs[0]
	if req.Component != "quest_events" {
		t.Fatalf("fire must route to the capability-discovered sink component, got %q", req.Component)
	}
	if req.Method != "fire" {
		t.Fatalf("fire must use method=fire, got %q", req.Method)
	}

	var got QuestEvent
	if err := json.Unmarshal(req.Params, &got); err != nil {
		t.Fatalf("params not a QuestEvent: %v", err)
	}
	if got.Action != "new" || got.QuestID != "q-1" || got.QuestTitle != "Title" || got.Summary != "sum" || got.StrandID != "s-1" {
		t.Fatalf("unexpected fired payload: %+v", got)
	}
	if got.Timestamp == "" {
		t.Fatal("firer must stamp a timestamp")
	}
}

// TestRouterQuestFirer_NoSinkNoOpsGracefully is the fire-and-forget
// graceful-absent case: when NO component advertises quest:activity-sink the
// firer must not route, must not block, and (by the void Fire signature) never
// propagates an error to the caller.
func TestRouterQuestFirer_NoSinkNoOpsGracefully(t *testing.T) {
	router := newFakeQuestRouter("") // no component advertises the capability
	firer := NewRouterQuestFirer(router)

	firer.Fire(QuestEvent{Action: "new", StrandID: "s-1"})

	// Give any (incorrect) goroutine a chance to route.
	select {
	case <-router.called:
		t.Fatal("firer must not route when no quest:activity-sink component is active")
	case <-time.After(200 * time.Millisecond):
	}
	if n := len(router.routedRequests()); n != 0 {
		t.Fatalf("expected no routed requests, got %d", n)
	}
}

func TestRouterQuestFirer_RouteErrorIsSwallowed(t *testing.T) {
	router := newFakeQuestRouter("quest_events")
	router.err = context.DeadlineExceeded
	firer := NewRouterQuestFirer(router)

	// Must not panic / must not block the caller.
	firer.Fire(QuestEvent{Action: "done", StrandID: "s-1"})
	router.waitForCall(t)
}

func TestRouterQuestFirer_NilRouterIsSafe(t *testing.T) {
	firer := NewRouterQuestFirer(nil)
	// Must be a no-op, never panic.
	firer.Fire(QuestEvent{Action: "new", StrandID: "s-1"})
}

func TestDispatchQuestEventProtocolRefusal(t *testing.T) {
	wire := &plugin.ProtocolError{
		Code:    "INVALID_PARAMS",
		Message: "event refused",
		Details: map[string]any{"next_action": "retry after recovery"},
	}
	router := newFakeQuestRouter("sink")
	router.resp = &plugin.Response{Error: wire}
	err := dispatchQuestEvent(router, "sink", QuestEvent{})
	t.Run("message", func(t *testing.T) {
		if err == nil || err.Error() != "quest fire sink error: event refused" {
			t.Fatalf("error = %q, want %q", err, "quest fire sink error: event refused")
		}
	})
	t.Run("code_and_details", func(t *testing.T) {
		var refusal *plugin.ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatalf("errors.As(*ProtocolError) = false for %v", err)
		}
		if refusal.Code != "INVALID_PARAMS" || refusal.Details["next_action"] != "retry after recovery" {
			t.Errorf("code = %q, next_action = %v", refusal.Code, refusal.Details["next_action"])
		}
	})
}
