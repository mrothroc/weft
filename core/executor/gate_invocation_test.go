package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// The vectors were produced by the coordinator's own identity function
// (services/c2/c2lib/review_checkpoint.go:71, reviewInvocationID, in the cloud
// coordinator repository) and independently by a Python implementation of the
// same layout. A drift on either side refuses every recorded invocation.
func TestGateInvocationIDGoldenVectors(t *testing.T) {
	input := GateInputHash([]byte(`{"root":"/w"}`))
	if input != "95353f24916503e5c28932c3b700e9b057464a99aaaaff5a716183221a2e253d" {
		t.Fatalf("input hash = %s", input)
	}
	for _, tc := range []struct {
		name  string
		parts [6]string
		want  string
	}{
		{"ascii", [6]string{"scope-a", "task-1", "draft", "judge", input, "run-1"}, "1e12016cd374d0c730eaabd03c91b113c2f03b8ae02a5f10f9b30d65b6f1abff"},
		{"all empty", [6]string{}, "17b0761f87b081d5cf10757ccc89f12be355c70e2e29df288b65b30710dcbcd1"},
		// Without the length prefix "ab"+"c" and "a"+"bc" would collide.
		{"boundary left", [6]string{"ab", "c"}, "8185d7bcdea210804656963c87ff42714e5f4e14a74f856c4d45f14744a5d967"},
		{"boundary right", [6]string{"a", "bc"}, "d264f32326996bc3602a591e17c95fa8a6b6b696c0c25ea616a4a6650cbbe818"},
		// Lengths are UTF-8 byte lengths, not rune counts.
		{"utf8", [6]string{"scope-é", "task-ü", "状态", "judge", input, "run-2"}, "b1d6ec1f0cb272e066e887da3c242b04154612bc84d09a1cef57b83e5f234a06"},
	} {
		p := tc.parts
		if got := GateInvocationID(p[0], p[1], p[2], p[3], p[4], p[5]); got != tc.want {
			t.Errorf("%s: id = %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestBuildGateCheckpointMintsOneCommandPerBuild(t *testing.T) {
	params := GateCheckpointParams{TaskID: "task-1", LeaseToken: "tok", GateNames: []string{"judge"}}
	first, second := BuildGateCheckpoint(params), BuildGateCheckpoint(params)
	for _, id := range []string{first.CommandID, second.CommandID} {
		if id == "" || strings.ContainsAny(id, "/.") {
			t.Fatalf("command id %q is not a usable document key", id)
		}
	}
	// Identical content is still a distinct command: a content-derived key
	// would replay an older receipt and silently skip a later write.
	if first.CommandID == second.CommandID {
		t.Fatalf("two builds share command id %q", first.CommandID)
	}
}

func TestReissueCheckpointCommandChangesOnlyCommandID(t *testing.T) {
	cp := BuildGateCheckpoint(GateCheckpointParams{TaskID: "task-1", LeaseToken: "tok", GateNames: []string{"judge"}})
	next := ReissueCheckpointCommand(cp)
	if next.CommandID == "" || next.CommandID == cp.CommandID {
		t.Fatalf("reissued command id %q, original %q", next.CommandID, cp.CommandID)
	}
	next.CommandID = cp.CommandID
	a, _ := json.Marshal(cp)
	b, _ := json.Marshal(next)
	if string(a) != string(b) {
		t.Fatalf("reissue changed more than the command id:\n%s\n%s", a, b)
	}
}

func TestSaveCheckpointMeteredRefusesMissingCommandID(t *testing.T) {
	store := newMockCheckpointStore()
	cp := BuildGateCheckpoint(GateCheckpointParams{TaskID: "task-1", LeaseToken: "tok"})
	cp.CommandID = ""
	if SaveCheckpointMetered(context.Background(), store, cp) {
		t.Fatal("a checkpoint without a command id was reported saved")
	}
	if store.saveCount != 0 {
		t.Fatalf("store called %d times for an unidentified command", store.saveCount)
	}
}

func TestGateCheckpointWireNames(t *testing.T) {
	cp := GateCheckpoint{CommandID: "cmd", Invocations: []GateInvocation{{
		ExplicitRunID: "run", State: "s", GateName: "g", InputHash: "h", InvocationID: "i",
		SessionID: "sess", ReservationID: "res", Status: GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"X"}`),
	}}}
	raw, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		CommandID   string                       `json:"command_id"`
		Invocations []map[string]json.RawMessage `json:"gate_invocations"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.CommandID != "cmd" || len(decoded.Invocations) != 1 {
		t.Fatalf("wire = %s", raw)
	}
	for _, key := range []string{"explicit_run_id", "state", "gate_name", "input_hash", "invocation_id", "session_id", "reservation_id", "status", "refusal"} {
		if _, ok := decoded.Invocations[0][key]; !ok {
			t.Errorf("invocation wire lacks %q: %s", key, raw)
		}
	}
	if string(decoded.Invocations[0]["status"]) != `"HUMAN_BLOCKED"` {
		t.Fatalf("status wire = %s", decoded.Invocations[0]["status"])
	}
}

// scopedStore is a checkpoint store that verifies invocation identity.
type scopedStore struct {
	*mockCheckpointStore
	scope string
}

func (s scopedStore) InvocationScope() string { return s.scope }

type saveCounter struct {
	mu    sync.Mutex
	calls int
	fail  bool
	sent  [][]GateInvocation
	l     *GateInvocationLedger
}

func (c *saveCounter) save(context.Context) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	pending := c.l.Pending()
	c.sent = append(c.sent, pending)
	if c.fail {
		return false
	}
	c.l.Acknowledge(pending)
	return true
}

func dispatchRequest(store CheckpointStore, c *saveCounter, input string, gates ...string) GateDispatchRequest {
	return GateDispatchRequest{Store: store, TaskID: "task-1", RunID: "run-1", State: "draft", GateNames: gates, Input: []byte(input), Save: c.save}
}

type refusalError struct{ payload json.RawMessage }

func (e refusalError) Error() string                          { return "refused" }
func (e refusalError) GateInvocationRefusal() json.RawMessage { return e.payload }

func TestGateDispatchWithoutScoperRecordsNothing(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	ctx, d, err := ledger.BeginDispatch(context.Background(), dispatchRequest(newMockCheckpointStore(), c, "{}", "judge"))
	if err != nil || d != nil || c.calls != 0 || len(ledger.Pending()) != 0 {
		t.Fatalf("unscoped dispatch: err=%v dispatch=%v saves=%d", err, d, c.calls)
	}
	if _, ok := GateInvocationFromContext(ctx, "judge"); ok {
		t.Fatal("unscoped dispatch carried an invocation")
	}
	if got := d.Finish(ctx, nil); got != nil {
		t.Fatalf("nil dispatch finish = %v", got)
	}
}

// A store that verifies identity but cannot name its scope must not let a
// dispatch proceed unrecorded: that is exactly the silent gap identity closes.
func TestGateDispatchRefusesEmptyScopeOrRun(t *testing.T) {
	for name, mutate := range map[string]func(*GateDispatchRequest){
		"empty scope": func(r *GateDispatchRequest) { r.Store = scopedStore{newMockCheckpointStore(), " "} },
		"empty run":   func(r *GateDispatchRequest) { r.RunID = "" },
	} {
		ledger := NewGateInvocationLedger(nil)
		c := &saveCounter{l: ledger}
		req := dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge")
		mutate(&req)
		_, _, err := ledger.BeginDispatch(context.Background(), req)
		if !errors.Is(err, ErrGateInvocationIdentity) {
			t.Errorf("%s: err = %v, want ErrGateInvocationIdentity", name, err)
		}
		if c.calls != 0 {
			t.Errorf("%s: saved %d times", name, c.calls)
		}
	}
}

func TestGateDispatchPersistsIdentityBeforeDispatch(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	store := scopedStore{newMockCheckpointStore(), "scope-a"}
	ctx, d, err := ledger.BeginDispatch(context.Background(), dispatchRequest(store, c, `{"root":"/w"}`, "judge"))
	if err != nil {
		t.Fatal(err)
	}
	if c.calls != 1 || len(c.sent[0]) != 1 {
		t.Fatalf("pre-dispatch saves=%d sent=%v", c.calls, c.sent)
	}
	got := c.sent[0][0]
	want := GateInvocation{ExplicitRunID: "run-1", State: "draft", GateName: "judge", InputHash: GateInputHash([]byte(`{"root":"/w"}`)), Status: GateInvocationPending}
	want.InvocationID = GateInvocationID("scope-a", "task-1", "draft", "judge", want.InputHash, "run-1")
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("persisted %+v, want %+v", got, want)
	}
	carried, ok := GateInvocationFromContext(ctx, "judge")
	if !ok || carried.InvocationID != want.InvocationID {
		t.Fatalf("context invocation = %+v ok=%v", carried, ok)
	}
	if err := d.Finish(ctx, nil); err != nil {
		t.Fatal(err)
	}
	pending := ledger.Pending()
	if len(pending) != 1 || pending[0].Status != GateInvocationCompleted {
		t.Fatalf("after finish pending = %+v", pending)
	}
}

func TestGateDispatchRefusedWhenIdentityNotPersisted(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger, fail: true}
	_, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	var persist *GateInvocationPersistError
	if !errors.As(err, &persist) {
		t.Fatalf("err = %v, want GateInvocationPersistError", err)
	}
}

// An automatic retry, timeout retry or resume of the same evaluation reuses
// the identity; changed input is a different evaluation.
func TestGateDispatchReusesIdentityForSameEvaluation(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	store := scopedStore{newMockCheckpointStore(), "scope-a"}
	ctx1, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(store, c, "{}", "judge"))
	if err != nil {
		t.Fatal(err)
	}
	ctx2, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(store, c, "{}", "judge"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := GateInvocationFromContext(ctx1, "judge")
	b, _ := GateInvocationFromContext(ctx2, "judge")
	if a.InvocationID != b.InvocationID || c.calls != 1 {
		t.Fatalf("retry minted %s vs %s with %d saves", a.InvocationID, b.InvocationID, c.calls)
	}
	ctx3, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(store, c, `{"changed":true}`, "judge"))
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := GateInvocationFromContext(ctx3, "judge"); d.InvocationID == a.InvocationID {
		t.Fatal("changed input reused the identity")
	}
}

// Crash and resume: a ledger seeded from the stored checkpoint recovers the
// same admitted invocation, including its server-side attachment, without a
// new identity or a redundant write.
func TestGateDispatchRecoversSeededInvocation(t *testing.T) {
	input := GateInputHash([]byte("{}"))
	prior := GateInvocation{ExplicitRunID: "run-1", State: "draft", GateName: "judge", InputHash: input,
		InvocationID: GateInvocationID("scope-a", "task-1", "draft", "judge", input, "run-1"),
		SessionID:    "sess-1", ReservationID: "res-1", Status: GateInvocationRunning}
	ledger := NewGateInvocationLedger([]GateInvocation{prior})
	c := &saveCounter{l: ledger}
	ctx, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	if err != nil {
		t.Fatal(err)
	}
	got, _ := GateInvocationFromContext(ctx, "judge")
	if fmt.Sprint(got) != fmt.Sprint(prior) || c.calls != 0 {
		t.Fatalf("recovered %+v with %d saves, want %+v", got, c.calls, prior)
	}
}

func TestGateDispatchHonoursHumanBlocked(t *testing.T) {
	input := GateInputHash([]byte("{}"))
	blocked := GateInvocation{ExplicitRunID: "run-1", State: "draft", GateName: "judge", InputHash: input,
		InvocationID: GateInvocationID("scope-a", "task-1", "draft", "judge", input, "run-1"),
		Status:       GateInvocationHumanBlocked, Refusal: json.RawMessage(`{"code":"X"}`)}
	// A block on another gate or input of the same run still stops dispatch:
	// refusal is held for the run, not for one evaluation.
	for name, req := range map[string]func(*saveCounter) GateDispatchRequest{
		"same evaluation": func(c *saveCounter) GateDispatchRequest {
			return dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge")
		},
		"other gate": func(c *saveCounter) GateDispatchRequest {
			return dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, `{"other":1}`, "lint")
		},
	} {
		ledger := NewGateInvocationLedger([]GateInvocation{blocked})
		c := &saveCounter{l: ledger}
		_, _, err := ledger.BeginDispatch(context.Background(), req(c))
		var be *GateInvocationBlockedError
		if !errors.As(err, &be) || be.Invocation.InvocationID != blocked.InvocationID {
			t.Errorf("%s: err = %v, want block on %s", name, err, blocked.InvocationID)
		}
		if c.calls != 0 {
			t.Errorf("%s: blocked dispatch saved %d times", name, c.calls)
		}
	}
	// A block from an earlier run does not hold a newly admitted run.
	old := blocked
	old.ExplicitRunID = "run-0"
	ledger := NewGateInvocationLedger([]GateInvocation{old})
	c := &saveCounter{l: ledger}
	if _, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge")); err != nil {
		t.Fatalf("earlier run's block held the new run: %v", err)
	}
}

func TestGateDispatchFinishRecordsRefusal(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	ctx, d, err := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	if err != nil {
		t.Fatal(err)
	}
	cause := fmt.Errorf("gate: %w", refusalError{json.RawMessage(`{"code":"SERVICE"}`)})
	err = d.Finish(ctx, cause)
	var be *GateInvocationBlockedError
	if !errors.As(err, &be) || !errors.Is(err, cause) {
		t.Fatalf("finish = %v", err)
	}
	if c.calls != 2 {
		t.Fatalf("refusal saves = %d, want pre-dispatch plus block", c.calls)
	}
	last := c.sent[1]
	if len(last) != 1 || last[0].Status != GateInvocationHumanBlocked || string(last[0].Refusal) != `{"code":"SERVICE"}` || last[0].RefusedAt != nil {
		t.Fatalf("block persisted as %+v", last)
	}
	// Invalid refusal JSON cannot poison the checkpoint encoding.
	ledger = NewGateInvocationLedger(nil)
	c = &saveCounter{l: ledger}
	ctx, d, _ = ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	_ = d.Finish(ctx, refusalError{json.RawMessage(`{`)})
	if p := ledger.Stored(); p[0].Status != GateInvocationHumanBlocked || p[0].Refusal != nil {
		t.Fatalf("invalid refusal recorded as %+v", p)
	}
}

func TestGateDispatchFinishLeavesOrdinaryErrorPending(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	ctx, d, _ := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	cause := errors.New("transport")
	if err := d.Finish(ctx, cause); err != cause {
		t.Fatalf("finish = %v", err)
	}
	inv, _ := GateInvocationFromContext(ctx, "judge")
	if inv.Status != GateInvocationPending {
		t.Fatalf("status = %s", inv.Status)
	}
}

func TestAttachGateInvocationPersistsSession(t *testing.T) {
	ledger := NewGateInvocationLedger(nil)
	c := &saveCounter{l: ledger}
	ctx, _, _ := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	if err := AttachGateInvocation(ctx, "judge", "sess-1", "res-1"); err != nil {
		t.Fatal(err)
	}
	if c.calls != 2 || c.sent[1][0].Status != GateInvocationRunning || c.sent[1][0].SessionID != "sess-1" || c.sent[1][0].ReservationID != "res-1" {
		t.Fatalf("attach persisted %+v after %d saves", c.sent, c.calls)
	}
	if err := AttachGateInvocation(ctx, "judge", "sess-2", ""); !errors.Is(err, ErrGateInvocationConflict) {
		t.Fatalf("rebinding session err = %v", err)
	}
	if err := AttachGateInvocation(context.Background(), "judge", "s", "r"); !errors.Is(err, ErrGateInvocationIdentity) {
		t.Fatalf("attach without dispatch err = %v", err)
	}
	c2 := &saveCounter{l: ledger}
	ctx, _, err := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c2, `{"x":1}`, "judge"))
	if err != nil {
		t.Fatal(err)
	}
	c2.fail = true
	var persist *GateInvocationPersistError
	if err := AttachGateInvocation(ctx, "judge", "sess-1", "res-1"); !errors.As(err, &persist) {
		t.Fatalf("attach with a failing save err = %v, want GateInvocationPersistError", err)
	}
}

// Only changed invocations are resent; acknowledged history stays with the
// store, so a long run does not grow every checkpoint write.
func TestGateInvocationLedgerSendsOnlyUnacknowledged(t *testing.T) {
	seed := GateInvocation{ExplicitRunID: "run-1", GateName: "old", InvocationID: "old", Status: GateInvocationCompleted}
	ledger := NewGateInvocationLedger([]GateInvocation{seed})
	if p := ledger.Pending(); len(p) != 0 {
		t.Fatalf("seeded history pending: %+v", p)
	}
	c := &saveCounter{l: ledger}
	ctx, d, _ := ledger.BeginDispatch(context.Background(), dispatchRequest(scopedStore{newMockCheckpointStore(), "scope-a"}, c, "{}", "judge"))
	if len(ledger.Pending()) != 0 {
		t.Fatal("acknowledged dispatch still pending")
	}
	_ = d.Finish(ctx, nil)
	snapshot := ledger.Pending()
	c.fail = true                                   // keep the attachment unacknowledged
	_ = AttachGateInvocation(ctx, "judge", "s", "") // changes the entry after the snapshot
	ledger.Acknowledge(snapshot)
	if p := ledger.Pending(); len(p) != 1 || p[0].SessionID != "s" {
		t.Fatalf("a change after the snapshot was acknowledged: %+v", p)
	}
}
