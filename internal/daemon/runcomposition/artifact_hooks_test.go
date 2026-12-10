package runcomposition

import (
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestArtifactContractRequiresSelectedDeclaration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	r := &promptBindingRouter{binding: plugin.ComponentBinding{Component: "daemon"}}
	if err := artifactDeclaration(r)(t.Context()); err == nil {
		t.Fatal("callable but undeclared artifact surface accepted")
	}
	r.binding.Capabilities = []plugin.CapabilityDecl{{Name: daemonproto.ArtifactHookCapability, Trust: "local"}}
	if err := artifactDeclaration(r)(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.err = &plugin.DaemonBindingsChangedError{Surface: "artifact hooks", OldOwner: "one", NewOwner: "two"}
	if err := artifactDeclaration(r)(t.Context()); !plugin.IsDaemonRestartRequired(err) {
		t.Fatalf("owner restart latch masked: %v", err)
	}
}
