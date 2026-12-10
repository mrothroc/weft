// Package clearanceport defines the optional storage port the pluginserver pool
// worktree clearance handlers assert from the plugin's lazy store. It lives
// under internal/storage so both the plugin's lazy proxy and the stdio server
// share one method set without either importing the other.
package clearanceport

import (
	"context"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Store is the worktree clearance surface the daemon pool handlers use. Like
// storage.DispatchWorkSessionStore it is an optional sub-interface: a store
// backend that cannot take pool clearance holds does not implement it, and the
// handler answers "worktree clearance store unavailable" rather than asserting
// a private shape.
type Store interface {
	BeginWorktreeClearance(context.Context, sqlite.WorktreeClearanceRequest) (bool, string, time.Time, error)
	EndWorktreeClearance(context.Context, string, string) error
}
