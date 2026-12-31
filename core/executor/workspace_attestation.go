package executor

import (
	"context"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// ObserveProvisionedRoot observes built-in ephemeral and private Git roots.
// The private witness cannot be supplied by serialized evidence.
func ObserveProvisionedRoot(ctx context.Context, ws *Workspace) (func(), error) {
	if ws == nil || (!ws.ephemeralRoot && (ws.ManagedIdentity == nil || !ws.ManagedIdentity.privateStore)) {
		return func() {}, nil
	}
	return coreplugin.ObserveLeaseRoot(ctx, ws.RootDir)
}
