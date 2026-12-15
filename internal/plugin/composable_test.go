package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin/bundled"
)

type stampEcho struct{ routerMockTransport }

func (*stampEcho) Send(_ context.Context, req *Request) (*Response, error) {
	return &Response{Result: req.RuntimeContext}, nil
}

func addStampProvider(t *testing.T, pm *PluginManager, id, source, component, flag string) *ManagedPlugin {
	t.Helper()
	raw := fmt.Sprintf("name: %s\nversion: v1\ntransport: stdio\nbinary: bin/p\ncomponents:\n  %s:\n    enabled: true\n    capabilities:\n      - name: sample\n        trust: local\n        %s\n", id, component, flag)
	m, err := ParseManifest([]byte(raw))
	if source == SourceInstalled {
		fields := strings.Replace(flag, "composable:", `,"composable":`, 1)
		pkg, e := ParsePackageManifest([]byte(fmt.Sprintf(`{"name":"%s","version":"v1","entry_point":"bin/p","components":{"%s":{"enabled":true,"capabilities":[{"name":"sample","trust":"local"%s}]}}}`, id, component, fields)))
		if e != nil {
			t.Fatal(e)
		}
		m = pkg.ToManifest()
	}
	if err != nil {
		t.Fatal(err)
	}
	mp := &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: m, Source: source}, Transport: &stampEcho{}, State: StateActive, ActiveComps: map[string]bool{component: true}}
	pm.InsertTestPlugin(id, mp)
	return mp
}

func TestRuntimeContextComposableProviders(t *testing.T) {
	for _, order := range []string{"ab", "ba", "abc", "acb", "bac", "bca", "cab", "cba"} {
		t.Run(order, func(t *testing.T) { checkStamp(t, order, true) })
	}
}
func TestNonComposableWinnerAgreesWithRegistry(t *testing.T) {
	for _, order := range []string{"ab", "ba", "abc", "cba"} {
		checkStamp(t, order, false)
	}
}

func checkStamp(t *testing.T, order string, multi bool) {
	t.Helper()
	pm := NewPluginManager()
	sources := map[string]string{"a": SourceUser, "b": SourceInstalled, "c": SourceProject}
	for _, id := range strings.Split(order, "") {
		flag := ""
		if multi {
			flag = "composable: true"
		} else if id == "b" {
			flag = "composable: false"
		}
		addStampProvider(t, pm, id, sources[id], "unit_"+id, flag)
	}
	if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}
	router := NewComponentRouter(pm)
	resp, err := router.RouteComponent(t.Context(), "unit_a", &Request{Method: "probe", RuntimeContext: json.RawMessage(`{"forged":true}`)})
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := transport.DecodeRuntimeContext(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{"a", "b"}
	if len(order) == 3 {
		ids = []string{"c", "a", "b"}
	}
	if !multi {
		ids = ids[:1]
	}
	var want []transport.CapabilityProvider
	for _, id := range ids {
		want = append(want, transport.CapabilityProvider{PluginIdentity: transport.PluginIdentity{PluginID: id, DiscoverySource: sources[id]}, Component: "unit_" + id})
	}
	if got := stamp.Capabilities["sample"]; !slices.Equal(got, want) {
		t.Errorf("providers %v, want %v", got, want)
	}
	contributions, ready := pm.ManifestCapabilityContributions()
	reg := capability.New()
	if !ready || reg.ReplaceNamespace("manifest", contributions) != nil {
		t.Fatal("missing registry snapshot")
	}
	providers := reg.Providers("sample")
	if len(providers) != len(want) || len(reg.Contributions()) != len(order) {
		t.Fatalf("providers %v, contributions %v", providers, reg.Contributions())
	}
	for i, p := range providers {
		if p.Source != want[i].PluginID || p.Component != want[i].Component || p.DiscoverySource != want[i].DiscoverySource {
			t.Fatalf("provider %d: %v", i, p)
		}
	}
	got, ok := router.ComponentForCapability("sample")
	if !ok || got != want[0].Component || len(reg.All()) != 1 || reg.All()[0].Component != got {
		t.Fatalf("route %q, primary %v", got, reg.All())
	}
}

// TestRuntimeContextListsBothReviewerProviders publishes review:reviewer-v1
// from the real bundled weft-local gates component and a user-installed
// command-reviewer component. Both opt in with composable: true, so the runtime
// context must carry both providers in precedence order, user before bundled.
func TestRuntimeContextListsBothReviewerProviders(t *testing.T) {
	data, err := bundled.FS.ReadFile("staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatalf("read staged weft-local manifest: %v", err)
	}
	weftLocal, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest(weft-local): %v", err)
	}

	const commandReviewerYAML = `name: command-reviewer
version: v1
transport: stdio
binary: bin/p
components:
  command_review:
    enabled: true
    capabilities:
      - name: review:reviewer-v1
        category: review
        trust: cloud
        label: Operator-configured command reviewer
        composable: true
`
	commandReviewer, err := ParseManifest([]byte(commandReviewerYAML))
	if err != nil {
		t.Fatalf("ParseManifest(command-reviewer): %v", err)
	}

	pm := NewPluginManager()
	pm.LoadDiscoveredWithTransport(DiscoveredPlugin{Manifest: weftLocal, Source: SourceBundled}, &stampEcho{})
	pm.LoadDiscoveredWithTransport(DiscoveredPlugin{Manifest: commandReviewer, Source: SourceUser}, &stampEcho{})
	if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}

	router := NewComponentRouter(pm)
	component, ok := router.ComponentForCapability("review:reviewer-v1")
	if !ok {
		t.Fatal("no component owns review:reviewer-v1")
	}
	resp, err := router.RouteComponent(t.Context(), component, &Request{Method: "probe"})
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := transport.DecodeRuntimeContext(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	got := stamp.Capabilities["review:reviewer-v1"]
	if len(got) != 2 {
		t.Fatalf("providers = %v, want command-reviewer and weft-local", got)
	}
	if got[0].PluginID != "command-reviewer" || got[0].Component != "command_review" {
		t.Fatalf("primary provider = %v, want command-reviewer/command_review", got[0])
	}
	if got[1].PluginID != "weft-local" || got[1].Component != "gates" {
		t.Fatalf("secondary provider = %v, want weft-local/gates", got[1])
	}
}

func TestProviderOwnershipChange(t *testing.T) {
	pm := NewPluginManager()
	addStampProvider(t, pm, "bundled", SourceBundled, "shared", "")
	addStampProvider(t, pm, "embedded", SourceEmbedded, "shared", "composable: true")
	addStampProvider(t, pm, "secondary", SourceBundled, "other", "composable: true")
	inactive := addStampProvider(t, pm, "off", SourceProject, "unused", "")
	inactive.Discovered.Manifest.Components.Get("unused").Enabled = false
	router := NewComponentRouter(pm)
	for _, winner := range []string{"embedded", "project"} {
		if winner == "project" {
			addStampProvider(t, pm, winner, SourceProject, "shared", "composable: true")
		}
		if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
			t.Fatal(err)
		}
		resp, err := router.RouteComponent(t.Context(), "shared", &Request{Method: "probe"})
		if err != nil {
			t.Fatal(err)
		}
		stamp, err := transport.DecodeRuntimeContext(resp.Result)
		if err != nil {
			t.Fatal(err)
		}
		got := stamp.Capabilities["sample"]
		if len(got) != 2 || got[0].PluginID != winner || got[1].PluginID != "secondary" {
			t.Fatalf("providers %v", got)
		}
	}
}

func TestMixedComposablePublicationRefused(t *testing.T) {
	for _, order := range []string{"ab", "ba"} {
		pm := NewPluginManager()
		for _, id := range strings.Split(order, "") {
			addStampProvider(t, pm, id, SourceUser, id, "composable: true")
		}
		cfg := coreplugin.ConfigSnapshot{}
		if _, err := pm.Reconcile(cfg); err != nil {
			t.Fatal(err)
		}
		mp := addStampProvider(t, pm, "b", SourceUser, "b", "")
		if _, err := pm.Reconcile(cfg); err == nil || !strings.Contains(err.Error(), "sample") {
			t.Errorf("mixed declarations accepted: %v", err)
		}
		router := NewComponentRouter(pm)
		if _, ok := router.ComponentForCapability("sample"); ok {
			t.Error("conflicted route available")
		}
		if _, ready := pm.ManifestCapabilityContributions(); ready {
			t.Error("conflicted snapshot published")
		}
		req := &Request{Method: "probe"}
		if _, err := router.RouteComponent(t.Context(), "b", req); err == nil {
			t.Error("routed send admitted")
		}
		tool := pm.BindToolRuntimeContext(mp.Transport, ServingIdentityFromDiscovered(mp.Discovered))
		if _, err := tool.Send(t.Context(), req); err == nil {
			t.Error("tool send admitted")
		}
		addStampProvider(t, pm, "b", SourceUser, "b", "composable: true")
		if _, err := pm.Reconcile(cfg); err != nil {
			t.Fatal(err)
		}
		if _, ok := router.ComponentForCapability("sample"); !ok {
			t.Fatal("route did not recover")
		}
	}
}
func TestComposableAdmissionLimits(t *testing.T) {
	t.Run("mixed alongside unrelated duplicate", func(t *testing.T) {
		pm := NewPluginManager()
		mp := addStampProvider(t, pm, "a", SourceUser, "a", "")
		c := mp.Discovered.Manifest.Components.Get("a")
		c.Capabilities = append(c.Capabilities, CapabilityDecl{Name: "sample", Trust: "cloud"}, CapabilityDecl{Name: "mixed", Trust: "local"}, CapabilityDecl{Name: "mixed", Trust: "local", Composable: true})
		if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); !errors.Is(err, ErrCapabilityConflict) {
			t.Fatalf("mixed declarations masked: %v", err)
		}
	})
	for _, tc := range []struct{ name, trust string }{{"", "local"}, {"   ", "local"}, {"sample", "unknown"}} {
		pm := NewPluginManager()
		mp := addStampProvider(t, pm, "a", SourceUser, "a", "composable: true")
		d := &mp.Discovered.Manifest.Components.Get("a").Capabilities[0]
		d.Name, d.Trust = tc.name, tc.trust
		if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err == nil {
			t.Errorf("invalid opt-in admitted: %+v", tc)
		}
	}
	pm := NewPluginManager()
	mp := addStampProvider(t, pm, "a", SourceUser, "a", "composable: true")
	mp.Discovered.Manifest.Components.Get("a").Capabilities[0].Name = strings.Repeat("x", 64<<10)
	if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewComponentRouter(pm).RouteComponent(t.Context(), "a", &Request{Method: "probe"}); err == nil {
		t.Error("oversized stamp sent")
	}
}
