package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/clearanceport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// worktreeClearancePort is the shared clearance store surface the handlers
// assert from the plugin's lazy store. It is an alias, not a separate
// declaration, so it cannot drift from clearanceport.Store.
type worktreeClearancePort = clearanceport.Store

func worktreeClearanceError(err error) error {
	if errors.Is(err, model.ErrInvalid) || errors.Is(err, sqlite.ErrWorktreeClearanceOwner) {
		return daemonproto.Error(daemonproto.CodeInvalidParams, err.Error())
	}
	return daemonproto.Error(daemonproto.CodeInternal, "worktree clearance failed")
}

// registerWorktreeClearance wires the core pool prune's exclusion protocol. The
// begin acknowledgement carries the same clear/reason shape the local prune
// uses, so the core can distinguish a held reference from a live hold.
func registerWorktreeClearance(registry *Registry, p *weftlocal.Plugin) []string {
	registry.Register("daemon", daemonproto.MethodPoolWorktreeClearanceBegin, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		params, err := daemonproto.DecodePoolWorktreeClearanceBeginParams(raw)
		if err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid pool worktree clearance begin")
		}
		port, ok := p.Store().(worktreeClearancePort)
		if !ok {
			return nil, daemonproto.Error(daemonproto.CodeInternal, "worktree clearance store unavailable")
		}
		clear, reason, expiresAt, err := port.BeginWorktreeClearance(ctx, sqlite.WorktreeClearanceRequest{
			HoldID:        params.HoldID,
			Owner:         params.Owner,
			TaskID:        params.TaskID,
			RunID:         params.RunID,
			WorkspacePath: params.WorkspacePath,
			RepoRoot:      params.RepoRoot,
			TTL:           time.Duration(params.TTLMS) * time.Millisecond,
		})
		if err != nil {
			return nil, worktreeClearanceError(err)
		}
		result := daemonproto.PoolWorktreeClearanceResult{Clear: clear, Reason: reason}
		if clear {
			result.ExpiresAt = timefmt.Format(expiresAt)
		}
		return json.Marshal(result)
	})
	registry.Register("daemon", daemonproto.MethodPoolWorktreeClearanceEnd, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		params, err := daemonproto.DecodePoolWorktreeClearanceEndParams(raw)
		if err != nil {
			return nil, daemonproto.Error(daemonproto.CodeInvalidParams, "invalid pool worktree clearance end")
		}
		port, ok := p.Store().(worktreeClearancePort)
		if !ok {
			return nil, daemonproto.Error(daemonproto.CodeInternal, "worktree clearance store unavailable")
		}
		if err := port.EndWorktreeClearance(ctx, params.HoldID, params.Owner); err != nil {
			return nil, worktreeClearanceError(err)
		}
		return json.RawMessage(`{}`), nil
	})
	return []string{"daemon"}
}
