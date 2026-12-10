package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestDaemonBindingsNamedPlacementPinsAndPreservesRefusal(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(plugin.UserPluginDirectory(home), "edge-provider")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"name":"edge-provider","version":"1","binary":"edge","transport":"stdio","components":{"daemon":{"enabled":true},"worker":{"enabled":true,"capabilities":[{"name":"placement:edge","category":"worker","trust":"cloud"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "edge")
	const script = `#!/bin/sh
while IFS= read -r line; do
	id=$(printf '%s\n' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
	case "$line" in
		*'"component":"worker"'*'"method":"enqueue"'*)
			printf '{"type":"response","request_id":"%s","error":{"code":"PLACEMENT_PROVIDER_REFUSED","message":"provider text","details":{"placement":"edge","provider_code":"ENGINE_NOT_IN_IMAGE","retryable":false,"provider_details":{"diagnostic":"fixture"}}}}\n' "$id"
			;;
		*) exit 1 ;;
	esac
done
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	parsed, err := plugin.ParseManifest([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransport(binary)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	tr.StartReadLoop()
	pm := plugin.NewPluginManager()
	mp := &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Dir: dir, Source: plugin.SourceUser, Manifest: parsed},
		State:      plugin.StateActive, Transport: tr, ActiveComps: map[string]bool{"daemon": true, "worker": true},
	}
	pm.InsertTestPlugin("edge-provider", mp)
	bindings, err := ResolveDaemonBindings(root, executor.NewExecutorRegistry(), mcp.DispatchDeps{}, nil, nil, plugin.NewComponentRouter(pm), nil, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pm.Close() })
	provider, err := bindings.Deps.Placements.ResolvePlacement(t.Context(), "edge")
	if err != nil || !provider.SameOwner || provider.TaskOwner != "edge-provider" || provider.Owner != "edge-provider" || provider.Component != "worker" {
		t.Fatalf("unexpected placement binding: %+v, %v", provider, err)
	}
	t.Run("provider refusal", func(t *testing.T) {
		_, err := provider.Call(t.Context(), daemonproto.MethodEnqueue, json.RawMessage(`{}`))
		var protocolErr *transport.ProtocolError
		if !errors.As(err, &protocolErr) || protocolErr.Code != daemonproto.CodePlacementProviderRefused ||
			protocolErr.Details["provider_code"] != "ENGINE_NOT_IN_IMAGE" || !protocolErr.HasValidatedErrorEvidence() {
			t.Fatalf("want correlated transport protocol refusal, got %T %v", err, err)
		}
		refusal, err := daemonproto.DecodePlacementProviderRefusal(protocolErr, "edge")
		if err != nil || refusal.ProviderCode != "ENGINE_NOT_IN_IMAGE" || refusal.ProviderDetails["diagnostic"] != "fixture" {
			t.Fatalf("provider refusal did not survive routing: %+v, %v", refusal, err)
		}
	})

	t.Run("changed placement binding", func(t *testing.T) {
		// Replace the placement declaration without changing the daemon binding.
		parsed.Components.Get("worker").Capabilities = append(parsed.Components.Get("worker").Capabilities,
			plugin.CapabilityDecl{Name: "placement:other", Category: "worker", Trust: "cloud"})
		_, err := provider.Call(t.Context(), daemonproto.MethodEnqueue, json.RawMessage(`{}`))
		var changed *plugin.DaemonBindingsChangedError
		if !errors.As(err, &changed) {
			t.Fatalf("want restart required after placement binding changed, got %T %v", err, err)
		}
	})
}
