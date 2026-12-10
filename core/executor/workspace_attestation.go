package executor

import (
	"context"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// ObserveProvisionedRoot only observes roots allocated by a built-in ephemeral
// provisioner. The private witness cannot be supplied by serialized evidence.
func ObserveProvisionedRoot(ctx context.Context, ws *Workspace) (func(), error) {
	if ws == nil || !ws.ephemeralRoot {
		return func() {}, nil
	}
	return coreplugin.ObserveLeaseRoot(ctx, ws.RootDir)
}
