package poolbackend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/poolstore"
)

// PluginWorktreeClearance is the plugin-backed WorktreeClearance. It sends the
// clearance begin/end protocol over the selected provider session's Invoke.
type PluginWorktreeClearance struct {
	Invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Owner  string
	// Now defaults to time.Now. A custom clock must keep its monotonic reading
	// so Remaining is measured from before the request was sent.
	Now func() time.Time
}

type pluginWorktreeClearanceHold struct {
	start  time.Time
	ttl    time.Duration
	now    func() time.Time
	invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	holdID string
	owner  string
}

// Begin takes a live exclusion on the record's worktree path. The returned hold
// derives its own deadline from a monotonic reading captured BEFORE the request
// is sent; the plugin's expires_at is deliberately ignored.
func (c PluginWorktreeClearance) Begin(ctx context.Context, record executor.WorktreeRecord) (poolstore.WorktreeClearanceHold, string, error) {
	if c.Owner == "" || c.Invoke == nil {
		return nil, "", errors.New("plugin worktree clearance requires an owner and an invoke")
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	holdID := rand.Text()
	start := now()
	params := daemonproto.PoolWorktreeClearanceBeginParams{
		Version:       1,
		HoldID:        holdID,
		Owner:         c.Owner,
		TaskID:        record.TaskID,
		RunID:         record.RunID,
		WorkspacePath: record.RootDir,
		RepoRoot:      record.SourceRoot,
		TTLMS:         poolstore.WorktreeClearanceTTL.Milliseconds(),
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, "", err
	}
	resultRaw, err := c.Invoke(ctx, daemonproto.MethodPoolWorktreeClearanceBegin, raw)
	if err != nil {
		return nil, "", err
	}
	result, err := daemonproto.DecodePoolWorktreeClearanceResult(resultRaw)
	if err != nil {
		return nil, "", err
	}
	if !result.Clear {
		reason := result.Reason
		if reason == "" {
			reason = "clearance-refused"
		}
		return nil, reason, nil
	}
	return &pluginWorktreeClearanceHold{
		start: start, ttl: poolstore.WorktreeClearanceTTL, now: now,
		invoke: c.Invoke, holdID: holdID, owner: c.Owner,
	}, "", nil
}

func (h *pluginWorktreeClearanceHold) Remaining() time.Duration {
	return h.start.Add(h.ttl).Sub(h.now())
}

func (h *pluginWorktreeClearanceHold) End(ctx context.Context) error {
	params := daemonproto.PoolWorktreeClearanceEndParams{Version: 1, HoldID: h.holdID, Owner: h.owner}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	_, err = h.invoke(ctx, daemonproto.MethodPoolWorktreeClearanceEnd, raw)
	return err
}
