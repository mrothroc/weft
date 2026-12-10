package daemonproto

import (
	"encoding/json"
)

const (
	// MethodPoolWorktreeClearanceBegin takes a live exclusion on a worktree
	// path while the core pool prune checks references and removes the tree.
	MethodPoolWorktreeClearanceBegin = "pool_worktree_clearance_begin"
	// MethodPoolWorktreeClearanceEnd releases a clearance hold by exact identity.
	MethodPoolWorktreeClearanceEnd = "pool_worktree_clearance_end"
)

// PoolWorktreeClearanceBeginParams is one exclusion request. RepoRoot is the
// authoritative source root the path belongs to; the plugin validates it but
// stores only the canonical workspace path.
type PoolWorktreeClearanceBeginParams struct {
	Version       int    `json:"version"`
	HoldID        string `json:"hold_id"`
	Owner         string `json:"owner"`
	TaskID        string `json:"task_id"`
	RunID         string `json:"run_id"`
	WorkspacePath string `json:"workspace_path"`
	RepoRoot      string `json:"repo_root"`
	TTLMS         int64  `json:"ttl_ms"`
}

// PoolWorktreeClearanceEndParams releases one hold. The owner fence prevents an
// unrelated caller from cancelling a live exclusion.
type PoolWorktreeClearanceEndParams struct {
	Version int    `json:"version"`
	HoldID  string `json:"hold_id"`
	Owner   string `json:"owner"`
}

// PoolWorktreeClearanceResult reports whether the path cleared. A refusal names
// the reason; expires_at is set only when clear.
type PoolWorktreeClearanceResult struct {
	Clear     bool   `json:"clear"`
	Reason    string `json:"reason"`
	ExpiresAt string `json:"expires_at"`
}

func DecodePoolWorktreeClearanceBeginParams(raw json.RawMessage) (PoolWorktreeClearanceBeginParams, error) {
	var p PoolWorktreeClearanceBeginParams
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if p.Version != 1 {
		return p, Error(CodeInvalidParams, "unsupported pool worktree clearance version")
	}
	// Bound the raw wire value before the handler multiplies it by
	// time.Millisecond, which would otherwise wrap a huge value into range.
	// 600000ms is the store's 10m maximum.
	if p.TTLMS <= 0 || p.TTLMS > 600000 {
		return p, Error(CodeInvalidParams, "invalid pool worktree clearance ttl")
	}
	return p, nil
}

func DecodePoolWorktreeClearanceEndParams(raw json.RawMessage) (PoolWorktreeClearanceEndParams, error) {
	var p PoolWorktreeClearanceEndParams
	if err := DecodeClosed(raw, &p); err != nil {
		return p, err
	}
	if p.Version != 1 {
		return p, Error(CodeInvalidParams, "unsupported pool worktree clearance version")
	}
	return p, nil
}

func DecodePoolWorktreeClearanceResult(raw json.RawMessage) (PoolWorktreeClearanceResult, error) {
	var r PoolWorktreeClearanceResult
	if err := DecodeClosed(raw, &r); err != nil {
		return r, err
	}
	return r, nil
}
