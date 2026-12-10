package app

import (
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestLandGitBindingChangeRequiresRestart(t *testing.T) {
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	characterizationInsertAppPlugin(pm, "daemon-fixture", plugin.SourceBundled,
		&characterizationAppTransport{tag: "daemon-fixture"}, "daemon")
	characterizationInsertAppPlugin(pm, "git-before", plugin.SourceBundled,
		&characterizationAppTransport{tag: "git-before"}, wire.ComponentGitHost)
	config := coreplugin.NewConfigSnapshot(nil, nil)
	if _, err := pm.Reconcile(config); err != nil {
		t.Fatal(err)
	}
	router := plugin.NewComponentRouter(pm)
	daemon, err := ResolveDaemonRouting(router)
	if err != nil {
		t.Fatal(err)
	}
	land := &daemonBindingLatch{manager: pm, bindings: pm.ComponentBindings(wire.ComponentGitHost)}
	if err = land.check("land"); err != nil {
		t.Fatal(err)
	}
	unwatch := pm.OnOwnershipChange(func(_ []plugin.OwnershipChange) { _ = land.check("land") })
	defer unwatch()
	characterizationInsertAppPlugin(pm, "git-after", plugin.SourceInstalled,
		&characterizationAppTransport{tag: "git-after"}, wire.ComponentGitHost)
	if _, err = pm.Reconcile(config); err != nil {
		t.Fatal(err)
	}
	first := land.check("apply")
	if !plugin.IsDaemonRestartRequired(first) || land.check("prepare") != first {
		t.Fatalf("land restart latch did not hold: %v", first)
	}
	if err = daemon.ValidateBindings("daemon"); err != nil {
		t.Fatalf("Git-only change affected daemon routing: %v", err)
	}
}
