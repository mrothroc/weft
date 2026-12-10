package poolbackend

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

type clearanceCall struct {
	method string
	params json.RawMessage
}

func TestPluginWorktreeClearanceBeginRequestAndRemaining(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	var calls []clearanceCall
	invoke := func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		calls = append(calls, clearanceCall{method, params})
		// Advance the fake monotonic clock inside Invoke so Remaining must be
		// measured from the reading captured before the request.
		now = now.Add(30 * time.Second)
		return json.RawMessage(`{"clear":true,"reason":"","expires_at":"2040-01-02T03:04:05.000000000Z"}`), nil
	}
	c := PluginWorktreeClearance{Invoke: invoke, Owner: "owner-1", Now: func() time.Time { return now }}
	record := executor.WorktreeRecord{TaskID: "task-1", RunID: "run-1", RootDir: "/repo/tree", SourceRoot: "/repo"}

	hold, reason, err := c.Begin(context.Background(), record)
	if err != nil || reason != "" || hold == nil {
		t.Fatalf("Begin = %v, %q, %v", hold, reason, err)
	}
	if len(calls) != 1 || calls[0].method != daemonproto.MethodPoolWorktreeClearanceBegin {
		t.Fatalf("Begin calls = %+v", calls)
	}
	params, err := daemonproto.DecodePoolWorktreeClearanceBeginParams(calls[0].params)
	if err != nil {
		t.Fatalf("begin params refused: %v", err)
	}
	if params.Version != 1 || params.Owner != "owner-1" || params.HoldID == "" ||
		params.TaskID != "task-1" || params.RunID != "run-1" ||
		params.WorkspacePath != "/repo/tree" || params.RepoRoot != "/repo" {
		t.Fatalf("begin params = %+v", params)
	}
	if params.TTLMS != poolstore.WorktreeClearanceTTL.Milliseconds() {
		t.Fatalf("ttl_ms = %d, want %d", params.TTLMS, poolstore.WorktreeClearanceTTL.Milliseconds())
	}
	// expires_at is deliberate: the core ignores it and derives its own deadline
	// from the pre-send monotonic reading.
	if got, want := hold.Remaining(), poolstore.WorktreeClearanceTTL-30*time.Second; got != want {
		t.Fatalf("Remaining = %s, want %s", got, want)
	}
}

func TestPluginWorktreeClearanceRefusedReturnsReason(t *testing.T) {
	for name, tc := range map[string]struct {
		reply  string
		reason string
	}{
		"named reason": {`{"clear":false,"reason":"clearance-held"}`, "clearance-held"},
		"empty reason": {`{"clear":false,"reason":""}`, "clearance-refused"},
	} {
		t.Run(name, func(t *testing.T) {
			c := PluginWorktreeClearance{
				Owner: "owner-1",
				Invoke: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					return json.RawMessage(tc.reply), nil
				},
			}
			hold, reason, err := c.Begin(context.Background(), executor.WorktreeRecord{})
			if err != nil || hold != nil || reason != tc.reason {
				t.Fatalf("refused Begin = %v, %q, %v; want reason %q and no hold", hold, reason, err, tc.reason)
			}
		})
	}
}

func TestPluginWorktreeClearanceEndSendsOwner(t *testing.T) {
	var calls []clearanceCall
	invoke := func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		calls = append(calls, clearanceCall{method, params})
		if method == daemonproto.MethodPoolWorktreeClearanceBegin {
			return json.RawMessage(`{"clear":true,"reason":""}`), nil
		}
		return json.RawMessage(`{}`), nil
	}
	c := PluginWorktreeClearance{Invoke: invoke, Owner: "owner-1", Now: func() time.Time { return time.Now() }}
	hold, _, err := c.Begin(context.Background(), executor.WorktreeRecord{})
	if err != nil || hold == nil {
		t.Fatalf("Begin = %v, %v", hold, err)
	}
	if err := hold.End(context.Background()); err != nil {
		t.Fatalf("End: %v", err)
	}
	if len(calls) != 2 || calls[1].method != daemonproto.MethodPoolWorktreeClearanceEnd {
		t.Fatalf("End calls = %+v", calls)
	}
	begin, err := daemonproto.DecodePoolWorktreeClearanceBeginParams(calls[0].params)
	if err != nil {
		t.Fatal(err)
	}
	end, err := daemonproto.DecodePoolWorktreeClearanceEndParams(calls[1].params)
	if err != nil {
		t.Fatalf("end params refused: %v", err)
	}
	if end.Version != 1 || end.HoldID != begin.HoldID || end.Owner != "owner-1" {
		t.Fatalf("end params = %+v, begin hold = %q", end, begin.HoldID)
	}
}

func TestPluginWorktreeClearanceRequiresOwnerAndInvoke(t *testing.T) {
	invoked := false
	invoke := func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		invoked = true
		return json.RawMessage(`{"clear":true}`), nil
	}
	for name, c := range map[string]PluginWorktreeClearance{
		"empty owner": {Invoke: invoke},
		"nil invoke":  {Owner: "owner-1"},
	} {
		t.Run(name, func(t *testing.T) {
			hold, reason, err := c.Begin(context.Background(), executor.WorktreeRecord{})
			if err == nil || hold != nil || reason != "" {
				t.Fatalf("invalid clearance accepted: hold=%v reason=%q err=%v", hold, reason, err)
			}
			if !strings.Contains(err.Error(), "owner and an invoke") {
				t.Fatalf("unexpected refusal: %v", err)
			}
		})
	}
	if invoked {
		t.Fatal("invalid clearance reached Invoke")
	}
}
