package releasecode

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/plugin/transport"
)

// ActiveProvider resolves the single provider required by the local release
// policy. The transport supports multiple providers independently of that policy.
func ActiveProvider(ctx context.Context) (transport.PluginIdentity, error) {
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return transport.PluginIdentity{}, err
	}
	providers := snapshot.Capabilities["review:code"]
	if len(providers) != 1 {
		return transport.PluginIdentity{}, errors.New("host runtime context must identify exactly one active review:code provider")
	}
	return providers[0].PluginIdentity, nil
}
