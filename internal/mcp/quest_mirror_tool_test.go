package mcp

import (
	"context"
	"reflect"
	"sync"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

// fakeInnerTool is a stand-in for the quest PluginProxyTool. It returns a
// caller-supplied result/error and records the request it saw.
type fakeInnerTool struct {
	def    gomcp.Tool
	result *gomcp.CallToolResult
	err    error
	seen   gomcp.CallToolRequest
}

func (f *fakeInnerTool) Definition() gomcp.Tool { return f.def }

func (f *fakeInnerTool) Handle(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	f.seen = req
	return f.result, f.err
}

// recordingFirer captures fired events for assertion. Synchronous so tests
// observe the fire deterministically.
type recordingFirer struct {
	mu     sync.Mutex
	events []QuestEvent
}

func (r *recordingFirer) Fire(e QuestEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
}

func (r *recordingFirer) fired() []QuestEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]QuestEvent, len(r.events))
	copy(out, r.events)
	return out
}

func mirrorReq(args map[string]any) gomcp.CallToolRequest {
	var req gomcp.CallToolRequest
	req.Params.Name = "quest"
	req.Params.Arguments = args
	return req
}

func textResult(text string) *gomcp.CallToolResult {
	return gomcp.NewToolResultText(text)
}

func newTestMirror(inner Tool, firer QuestFirer) *QuestMirrorTool {
	return NewQuestMirrorTool(inner, firer, "s-test-strand")
}

func TestQuestMirrorTool_BuildEventPinsQuestResultContract(t *testing.T) {
	m := newTestMirror(&fakeInnerTool{}, nil)

	tests := []struct {
		name      string
		action    string
		args      map[string]any
		text      string
		wantFire  bool
		wantEvent QuestEvent
	}{
		{
			name:     "new parses quest object",
			action:   "new",
			args:     map[string]any{"action": "new", "title": "Build the thing"},
			text:     `{"id":"q-new","name":"Build the thing","summary":"fresh start","status":"active"}`,
			wantFire: true,
			wantEvent: QuestEvent{
				Action:     "new",
				QuestID:    "q-new",
				QuestTitle: "Build the thing",
				Summary:    "fresh start",
			},
		},
		{
			name:     "side parses quest object",
			action:   "side",
			args:     map[string]any{"action": "side", "title": "Investigate"},
			text:     `{"id":"q-side","name":"Investigate","summary":"branch context","status":"active"}`,
			wantFire: true,
			wantEvent: QuestEvent{
				Action:     "side",
				QuestID:    "q-side",
				QuestTitle: "Investigate",
				Summary:    "branch context",
			},
		},
		{
			name:     "done parses archived envelope and uses request summary",
			action:   "done",
			args:     map[string]any{"action": "done", "summary": "caller summary"},
			text:     `{"archived":{"id":"q-done","name":"Completed","summary":"stored summary"},"resumed":null}`,
			wantFire: true,
			wantEvent: QuestEvent{
				Action:     "done",
				QuestID:    "q-done",
				QuestTitle: "Completed",
				Summary:    "caller summary",
			},
		},
		{
			name:     "switch parses matched envelope",
			action:   "switch",
			args:     map[string]any{"action": "switch", "query": "resume"},
			text:     `{"matched":{"id":"q-switch","name":"Resume work","summary":"prior context"},"alternatives":[]}`,
			wantFire: true,
			wantEvent: QuestEvent{
				Action:     "switch",
				QuestID:    "q-switch",
				QuestTitle: "Resume work",
			},
		},
		{
			name:     "lobby fires bare action",
			action:   "lobby",
			args:     map[string]any{"action": "lobby"},
			text:     `{"status":"in_lobby"}`,
			wantFire: true,
			wantEvent: QuestEvent{
				Action: "lobby",
			},
		},
		{
			name:     "done noop does not fire",
			action:   "done",
			args:     map[string]any{"action": "done"},
			text:     `{"archived":null,"resumed":null}`,
			wantFire: false,
		},
		{
			name:     "switch with no match does not fire",
			action:   "switch",
			args:     map[string]any{"action": "switch", "query": "nope"},
			text:     `{"matched":{},"alternatives":[]}`,
			wantFire: false,
		},
		{
			name:     "parse failure does not fire",
			action:   "new",
			args:     map[string]any{"action": "new", "title": "Broken"},
			text:     `not json at all`,
			wantFire: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fire := m.buildEvent(tt.action, tt.args, tt.text)
			if fire != tt.wantFire {
				t.Fatalf("fire = %v, want %v (event=%+v)", fire, tt.wantFire, got)
			}
			if !tt.wantFire {
				return
			}
			if !reflect.DeepEqual(got, tt.wantEvent) {
				t.Fatalf("event = %+v, want %+v", got, tt.wantEvent)
			}
		})
	}
}

func TestQuestMirrorTool_DefinitionDelegates(t *testing.T) {
	inner := &fakeInnerTool{def: gomcp.Tool{Name: "quest", Description: "inner"}}
	m := newTestMirror(inner, &recordingFirer{})
	if m.Definition().Name != "quest" {
		t.Fatalf("Definition must delegate to inner; got %q", m.Definition().Name)
	}
}

func TestQuestMirrorTool_FiresOnSuccessfulNew(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"id":"q-1","name":"Build the thing","status":"active"}`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	_, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "new", "title": "Build the thing"}))
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}

	events := firer.fired()
	if len(events) != 1 {
		t.Fatalf("expected 1 fired event, got %d", len(events))
	}
	got := events[0]
	if got.Action != "new" || got.QuestID != "q-1" || got.QuestTitle != "Build the thing" || got.StrandID != "s-test-strand" {
		t.Fatalf("unexpected event: %+v", got)
	}
}

func TestQuestMirrorTool_FiresOnSwitchUsingMatched(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"matched":{"id":"q-9","name":"Resumed quest"},"alternatives":[]}`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "switch", "query": "res"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	events := firer.fired()
	if len(events) != 1 || events[0].QuestID != "q-9" || events[0].QuestTitle != "Resumed quest" {
		t.Fatalf("switch must fire matched quest: %+v", events)
	}
}

func TestQuestMirrorTool_FiresOnDoneWithArchived(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"archived":{"id":"q-2","name":"Old quest","summary":"done work"},"resumed":null}`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "done", "summary": "wrap up"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	events := firer.fired()
	if len(events) != 1 || events[0].QuestID != "q-2" || events[0].Action != "done" {
		t.Fatalf("done must fire archived quest: %+v", events)
	}
	// summary should come from the request args (the caller's intent).
	if events[0].Summary != "wrap up" {
		t.Fatalf("done event summary must reflect request summary, got %q", events[0].Summary)
	}
}

func TestQuestMirrorTool_DoneWithNoArchivedDoesNotFire(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"archived":null,"resumed":null}`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "done"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if n := len(firer.fired()); n != 0 {
		t.Fatalf("done with no archived quest (no-op) must not fire, got %d events", n)
	}
}

func TestQuestMirrorTool_FiresOnLobby(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"status":"in_lobby"}`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "lobby"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	events := firer.fired()
	if len(events) != 1 || events[0].Action != "lobby" {
		t.Fatalf("lobby must fire one event: %+v", events)
	}
	if events[0].QuestID != "" || events[0].QuestTitle != "" {
		t.Fatalf("lobby event must carry empty quest id/title: %+v", events[0])
	}
}

func TestQuestMirrorTool_ReadOnlyActionsDoNotFire(t *testing.T) {
	for _, action := range []string{"status", "journal"} {
		inner := &fakeInnerTool{result: textResult(`{"data":[]}`)}
		firer := &recordingFirer{}
		m := newTestMirror(inner, firer)

		if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": action})); err != nil {
			t.Fatalf("Handle(%s): %v", action, err)
		}
		if n := len(firer.fired()); n != 0 {
			t.Fatalf("read-only action %q must not fire, got %d events", action, n)
		}
	}
}

func TestQuestMirrorTool_FailedActionDoesNotFire(t *testing.T) {
	// Tool-level error: nil go-error but result.IsError true.
	inner := &fakeInnerTool{result: gomcp.NewToolResultError("invalid: title is required")}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "new"})); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if n := len(firer.fired()); n != 0 {
		t.Fatalf("failed mutating action must not fire (one-fire-per-success), got %d events", n)
	}
}

func TestQuestMirrorTool_GoErrorDoesNotFireAndPropagates(t *testing.T) {
	inner := &fakeInnerTool{result: nil, err: context.DeadlineExceeded}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	_, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "new", "title": "x"}))
	if err == nil {
		t.Fatal("Handle must propagate the inner go-error")
	}
	if n := len(firer.fired()); n != 0 {
		t.Fatalf("go-error must not fire, got %d events", n)
	}
}

func TestQuestMirrorTool_MalformedResultDoesNotFireOrFail(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`not json at all`)}
	firer := &recordingFirer{}
	m := newTestMirror(inner, firer)

	res, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "new", "title": "x"}))
	if err != nil {
		t.Fatalf("malformed result must not fail the tool call: %v", err)
	}
	if res == nil {
		t.Fatal("result must be returned unchanged")
	}
	if n := len(firer.fired()); n != 0 {
		t.Fatalf("unparseable result must not fire, got %d events", n)
	}
}

func TestQuestMirrorTool_NilFirerIsSafe(t *testing.T) {
	inner := &fakeInnerTool{result: textResult(`{"id":"q-1","name":"t"}`)}
	m := NewQuestMirrorTool(inner, nil, "s-x")
	if _, err := m.Handle(context.Background(), mirrorReq(map[string]any{"action": "new", "title": "t"})); err != nil {
		t.Fatalf("nil firer must be safe: %v", err)
	}
}
