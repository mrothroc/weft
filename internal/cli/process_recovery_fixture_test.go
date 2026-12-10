package cli

import (
	"context"
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

func processRecoveryFixtureHost() public.ProcessHostIdentity {
	return public.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
}
func withProcessRecoveryIdentity(t *testing.T, read func(context.Context) (public.ProcessHostIdentity, error)) {
	t.Helper()
	prior := processRecoveryNativeHost
	processRecoveryNativeHost = read
	t.Cleanup(func() { processRecoveryNativeHost = prior })
}
func withProcessRecoveryFakeIdentity(t *testing.T) {
	t.Helper()
	withProcessRecoveryIdentity(t, func(context.Context) (public.ProcessHostIdentity, error) { return processRecoveryFixtureHost(), nil })
}
func processRecoveryFixtureRouter(t *testing.T) *plugin.ComponentRouter {
	t.Helper()
	withProcessRecoveryFakeIdentity(t)
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	pm.InsertTestPlugin("recovery-fixture", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "recovery-fixture", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery}}}})}, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: &releaseCLITransport{}})
	return plugin.NewComponentRouter(pm)
}

func nativeProcessRecoveryFixtureHost(t testing.TB) public.ProcessHostIdentity {
	t.Helper()
	host, err := procidentity.ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatalf("native process identity unavailable (machine/platform UUID, boot, process-view sources): %v", err)
	}
	return host
}
