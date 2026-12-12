package releasecode

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/transport"
)

// ActiveProvider resolves the single provider required by the local release
// policy. The transport supports multiple providers independently of that policy.
func ActiveProvider(ctx context.Context) (transport.PluginIdentity, error) {
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return transport.PluginIdentity{}, err
	}
	return activeProvider(snapshot)
}

// ReviewRecipient refuses a losing evaluator before it can supersede an approval.
func ReviewRecipient(ctx context.Context) (transport.PluginIdentity, error) {
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return transport.PluginIdentity{}, err
	}
	active, err := activeProvider(snapshot)
	if err != nil {
		return transport.PluginIdentity{}, err
	}
	if snapshot.Recipient != active {
		return transport.PluginIdentity{}, fmt.Errorf("run the release-scoped review with the active review:code provider %q (%s)", active.PluginID, active.DiscoverySource)
	}
	return snapshot.Recipient, nil
}

func activeProvider(snapshot *transport.RuntimeContext) (transport.PluginIdentity, error) {
	providers := snapshot.Capabilities["review:code"]
	if len(providers) != 1 {
		return transport.PluginIdentity{}, errors.New("host runtime context must identify exactly one active review:code provider")
	}
	return providers[0].PluginIdentity, nil
}
