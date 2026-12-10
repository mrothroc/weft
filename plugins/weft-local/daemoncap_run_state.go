package weftlocal

import (
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/runstate"
)

// NewRunStateWriter consumes provider-authenticated context and authority. It
// creates no state on reads and does not expose the plugin's storage handle.
func (c *DaemonCapabilities) NewRunStateWriter(context executor.RunStateContext, authority executor.MutationAuthority) (executor.RunStateStore, error) {
	return runstate.NewWriter(runstate.New(filepath.Join(context.ScopeID, ".weft", "daemon.db")), context, authority, nil)
}
