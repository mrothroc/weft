package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// routerMockTransport returns a fixed response containing the plugin name.
type routerMockTransport struct {
	name string
}

func (m *routerMockTransport) Send(_ context.Context, req *Request) (*Response, error) {
	result, _ := json.Marshal(map[string]string{"plugin": m.name, "component": req.Component})
	return &Response{Type: TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (m *routerMockTransport) Listen(_ context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}

func (m *routerMockTransport) Close() error { return nil }

func TestComponentRouter_ReviewRoute(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["review-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "review-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "review-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}

	router := NewComponentRouter(pm)
	resp, err := router.RouteReview(context.Background(), &Request{Method: "probe", RequestID: "r1"})
	if err != nil {
		t.Fatalf("RouteReview: %v", err)
	}
	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if result["plugin"] != "review-plugin" {
		t.Errorf("plugin = %q, want %q", result["plugin"], "review-plugin")
	}
	if result["component"] != "review" {
		t.Errorf("component = %q, want %q", result["component"], "review")
	}
}

func TestComponentRouter_ComponentForCapability(t *testing.T) {
	pm := NewPluginManager()
	// Interactive quest provider: owns the "quest" component but declares NO
	// activity-sink capability, so it must never be selected as the sink.
	pm.plugins["local-quest"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "local-quest",
				Components: NewComponentMap(map[string]*Component{
					"quest": {Enabled: true},
				}),
			},
			Source: "bundled",
		},
		Transport:   &routerMockTransport{name: "local-quest"},
		State:       StateActive,
		ActiveComps: map[string]bool{"quest": true},
	}
	// Cloud sink: owns "quest_events" advertising the quest:activity-sink capability.
	pm.plugins["cloud-sink"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "cloud-sink",
				Components: NewComponentMap(map[string]*Component{
					"quest_events": {
						Enabled:      true,
						Capabilities: []CapabilityDecl{{Name: "quest:activity-sink", Category: "quest", Trust: "cloud"}},
					},
				}),
			},
			Source: "user",
		},
		Transport:   &routerMockTransport{name: "cloud-sink"},
		State:       StateActive,
		ActiveComps: map[string]bool{"quest_events": true},
	}

	router := NewComponentRouter(pm)

	name, ok := router.ComponentForCapability("quest:activity-sink")
	if !ok {
		t.Fatal("expected a component advertising quest:activity-sink")
	}
	if name != "quest_events" {
		t.Fatalf("resolved sink component = %q, want quest_events", name)
	}

	// An empty capability name and an unadvertised capability both resolve to no
	// provider (graceful-absent).
	if _, ok := router.ComponentForCapability(""); ok {
		t.Fatal("empty capability name must not resolve a provider")
	}
	if _, ok := router.ComponentForCapability("quest:does-not-exist"); ok {
		t.Fatal("unadvertised capability must not resolve a provider")
	}
}

func TestComponentRouter_ComponentForCapabilityNoProvider(t *testing.T) {
	pm := NewPluginManager()
	// Only an interactive quest provider is active — it advertises no sink
	// capability, so the firer's lookup must report absence.
	pm.plugins["local-quest"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "local-quest",
				Components: NewComponentMap(map[string]*Component{
					"quest": {Enabled: true},
				}),
			},
			Source: "bundled",
		},
		Transport:   &routerMockTransport{name: "local-quest"},
		State:       StateActive,
		ActiveComps: map[string]bool{"quest": true},
	}

	router := NewComponentRouter(pm)
	if name, ok := router.ComponentForCapability("quest:activity-sink"); ok {
		t.Fatalf("expected no sink provider, got %q", name)
	}
}

func TestComponentRouter_ReviewGateForTypeUsesManifestGate(t *testing.T) {
	canonicalCodeGate := strings.ReplaceAll("code-review", "-", "_")
	pm := NewPluginManager()
	pm.plugins["review-plugin"] = &ManagedPlugin{
		Discovered: DiscoveredPlugin{
			Manifest: &Manifest{
				Name: "review-plugin",
				Components: NewComponentMap(map[string]*Component{
					"review": &Component{
						Enabled:          true,
						HandlesGateTypes: []string{canonicalCodeGate},
					},
				}),
			},
			Source: "user",
		},
		Transport:   &routerMockTransport{name: "review-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}

	got, ok := NewComponentRouter(pm).ReviewGateForType("code")
	if !ok {
		t.Fatal("ReviewGateForType did not report a manifest match")
	}
	if got != canonicalCodeGate {
		t.Fatalf("ReviewGateForType = %q, want %q", got, canonicalCodeGate)
	}
}

func TestComponentRouter_ProjectOverridesUser(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["user-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "user-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "user-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}
	pm.plugins["project-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "project-plugin"}, Source: "project"},
		Transport:   &routerMockTransport{name: "project-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true},
	}

	router := NewComponentRouter(pm)
	resp, err := router.RouteReview(context.Background(), &Request{Method: "probe", RequestID: "r1"})
	if err != nil {
		t.Fatalf("RouteReview: %v", err)
	}
	var result map[string]string
	_ = json.Unmarshal(resp.Result, &result)
	if result["plugin"] != "project-plugin" {
		t.Errorf("expected project-plugin to win, got %q", result["plugin"])
	}
}

func TestComponentRouter_NoProvider(t *testing.T) {
	pm := NewPluginManager()
	router := NewComponentRouter(pm)

	_, err := router.RouteReview(context.Background(), &Request{Method: "probe"})
	if err == nil {
		t.Fatal("expected error for no provider")
	}
}

func TestComponentRouter_StorageRoute(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["storage-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "storage-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "storage-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"storage": true},
	}

	router := NewComponentRouter(pm)
	resp, err := router.RouteStorage(context.Background(), &Request{Method: "get", RequestID: "s1"})
	if err != nil {
		t.Fatalf("RouteStorage: %v", err)
	}
	var result map[string]string
	_ = json.Unmarshal(resp.Result, &result)
	if result["plugin"] != "storage-plugin" {
		t.Errorf("plugin = %q, want %q", result["plugin"], "storage-plugin")
	}
}

func TestComponentRouter_DaemonProviderName(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["daemon-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "daemon-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "daemon-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	}

	router := NewComponentRouter(pm)
	if got := router.DaemonProviderName(); got != "daemon-plugin" {
		t.Errorf("DaemonProviderName = %q, want %q", got, "daemon-plugin")
	}
}

func TestComponentRouter_DaemonProviderNameAbsent(t *testing.T) {
	// No daemon provider at all: the name must be empty, exactly like
	// StorageProviderName. Callers render "none configured" for this case, so an
	// empty string is the contract, not a placeholder name.
	pm := NewPluginManager()
	router := NewComponentRouter(pm)
	if got := router.DaemonProviderName(); got != "" {
		t.Errorf("DaemonProviderName with no provider = %q, want empty", got)
	}
}

func TestComponentRouter_DeactivatedPluginNotRouted(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["inactive-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "inactive-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "inactive-plugin"},
		State:       StateInactive,
		ActiveComps: map[string]bool{"review": true},
	}

	router := NewComponentRouter(pm)
	_, err := router.RouteReview(context.Background(), &Request{Method: "probe"})
	if err == nil {
		t.Fatal("expected error: inactive plugin should not be routed to")
	}
}

func TestResourceComponentRouting(t *testing.T) {
	t.Run("routes to resource provider plugin", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["resource-plugin"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "resource-plugin"}, Source: "user"},
			Transport:   &routerMockTransport{name: "resource-plugin"},
			State:       StateActive,
			ActiveComps: map[string]bool{"resources": true},
		}

		router := NewComponentRouter(pm)

		// HasResourceProvider should return true.
		if !router.HasResourceProvider() {
			t.Fatal("expected HasResourceProvider=true")
		}

		// RouteResource should dispatch to the resource plugin.
		resp, err := router.RouteResource(context.Background(), &Request{Method: "query", RequestID: "rq1"})
		if err != nil {
			t.Fatalf("RouteResource: %v", err)
		}
		var result map[string]string
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if result["plugin"] != "resource-plugin" {
			t.Errorf("plugin = %q, want %q", result["plugin"], "resource-plugin")
		}
		if result["component"] != "resources" {
			t.Errorf("component = %q, want %q", result["component"], "resources")
		}
	})

	t.Run("no resource provider returns error", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["review-only"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "review-only"}, Source: "user"},
			Transport:   &routerMockTransport{name: "review-only"},
			State:       StateActive,
			ActiveComps: map[string]bool{"review": true},
		}

		router := NewComponentRouter(pm)

		if router.HasResourceProvider() {
			t.Fatal("expected HasResourceProvider=false when no resource plugin active")
		}

		_, err := router.RouteResource(context.Background(), &Request{Method: "query", RequestID: "rq2"})
		if err == nil {
			t.Fatal("expected error when no resource provider")
		}
	})

	t.Run("resource get routes correctly", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["resource-plugin"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "resource-plugin"}, Source: "user"},
			Transport:   &routerMockTransport{name: "resource-plugin"},
			State:       StateActive,
			ActiveComps: map[string]bool{"resources": true},
		}

		router := NewComponentRouter(pm)
		resp, err := router.RouteResource(context.Background(), &Request{Method: "get", RequestID: "rg1"})
		if err != nil {
			t.Fatalf("RouteResource get: %v", err)
		}
		var result map[string]string
		if err := json.Unmarshal(resp.Result, &result); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if result["plugin"] != "resource-plugin" {
			t.Errorf("plugin = %q, want %q", result["plugin"], "resource-plugin")
		}
	})

	t.Run("resource adapter routes through ComponentRouter", func(t *testing.T) {
		pm := NewPluginManager()
		pm.plugins["cloud"] = &ManagedPlugin{
			Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "cloud"}, Source: "user"},
			Transport:   &routerMockTransport{name: "cloud"},
			State:       StateActive,
			ActiveComps: map[string]bool{"resources": true},
		}

		router := NewComponentRouter(pm)
		adapter := &ResourceRouterAdapter{Router: router}

		if !adapter.HasProvider() {
			t.Fatal("expected adapter.HasProvider=true")
		}

		// Query through adapter.
		params, _ := json.Marshal(map[string]string{"query": "test query"})
		raw, err := adapter.Query(context.Background(), params)
		if err != nil {
			t.Fatalf("adapter.Query: %v", err)
		}
		var result map[string]string
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatalf("unmarshal query result: %v", err)
		}
		if result["plugin"] != "cloud" {
			t.Errorf("query plugin = %q, want %q", result["plugin"], "cloud")
		}

		// Get through adapter.
		raw, err = adapter.Get(context.Background(), "dec-123")
		if err != nil {
			t.Fatalf("adapter.Get: %v", err)
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatalf("unmarshal get result: %v", err)
		}
		if result["plugin"] != "cloud" {
			t.Errorf("get plugin = %q, want %q", result["plugin"], "cloud")
		}
	})

	t.Run("resource adapter HasProvider false when inactive", func(t *testing.T) {
		pm := NewPluginManager()
		router := NewComponentRouter(pm)
		adapter := &ResourceRouterAdapter{Router: router}

		if adapter.HasProvider() {
			t.Fatal("expected adapter.HasProvider=false when no plugins")
		}
	})
}

func TestComponentRouter_GenericComponentRouting(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["telemetry-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "telemetry-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "telemetry-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"telemetry": true},
	}

	router := NewComponentRouter(pm)
	if !router.HasComponentProvider("telemetry") {
		t.Fatal("expected HasComponentProvider=true for telemetry")
	}
	if router.HasComponentProvider("") {
		t.Fatal("expected HasComponentProvider=false for empty component")
	}

	resp, err := router.RouteComponent(context.Background(), "telemetry", &Request{Method: "publish", RequestID: "t1"})
	if err != nil {
		t.Fatalf("RouteComponent telemetry: %v", err)
	}
	var result map[string]string
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if result["plugin"] != "telemetry-plugin" {
		t.Errorf("plugin = %q, want %q", result["plugin"], "telemetry-plugin")
	}
	if result["component"] != "telemetry" {
		t.Errorf("component = %q, want %q", result["component"], "telemetry")
	}

	if _, err := router.RouteComponent(context.Background(), "", &Request{Method: "publish"}); err == nil {
		t.Fatal("expected error for empty component")
	}
}

func TestComponentRouter_NamedWrapperDelegatesToGenericComponentRouting(t *testing.T) {
	pm := NewPluginManager()
	pm.plugins["escalation-plugin"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "escalation-plugin"}, Source: "user"},
		Transport:   &routerMockTransport{name: "escalation-plugin"},
		State:       StateActive,
		ActiveComps: map[string]bool{"escalations": true},
	}

	router := NewComponentRouter(pm)
	if router.HasEscalationProvider() != router.HasComponentProvider("escalations") {
		t.Fatal("HasEscalationProvider did not match HasComponentProvider(\"escalations\")")
	}

	named, err := router.RouteEscalation(context.Background(), &Request{Method: "notify", RequestID: "e1"})
	if err != nil {
		t.Fatalf("RouteEscalation: %v", err)
	}
	generic, err := router.RouteComponent(context.Background(), "escalations", &Request{Method: "notify", RequestID: "e2"})
	if err != nil {
		t.Fatalf("RouteComponent escalations: %v", err)
	}

	var namedResult, genericResult map[string]string
	if err := json.Unmarshal(named.Result, &namedResult); err != nil {
		t.Fatalf("unmarshal named result: %v", err)
	}
	if err := json.Unmarshal(generic.Result, &genericResult); err != nil {
		t.Fatalf("unmarshal generic result: %v", err)
	}
	for _, result := range []map[string]string{namedResult, genericResult} {
		if result["plugin"] != "escalation-plugin" {
			t.Errorf("plugin = %q, want %q", result["plugin"], "escalation-plugin")
		}
		if result["component"] != "escalations" {
			t.Errorf("component = %q, want %q", result["component"], "escalations")
		}
	}
}

// TestInactiveComponentFallback verifies that when a plugin's specific component
// is not active, the router falls back to another plugin that provides the component.
func TestInactiveComponentFallback(t *testing.T) {
	pm := NewPluginManager()

	// "primary" plugin has review active but NOT storage.
	pm.plugins["primary"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "primary"}, Source: "project"},
		Transport:   &routerMockTransport{name: "primary"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true, "storage": false},
	}

	// "default" plugin has storage active — should be the fallback for storage.
	pm.plugins["default"] = &ManagedPlugin{
		Discovered:  DiscoveredPlugin{Manifest: &Manifest{Name: "default"}, Source: "user"},
		Transport:   &routerMockTransport{name: "default"},
		State:       StateActive,
		ActiveComps: map[string]bool{"review": true, "storage": true},
	}

	router := NewComponentRouter(pm)

	// Review should route to "primary" (project source takes priority).
	resp, err := router.RouteReview(context.Background(), &Request{Method: "probe", RequestID: "g1"})
	if err != nil {
		t.Fatalf("RouteReview: %v", err)
	}
	var result map[string]string
	_ = json.Unmarshal(resp.Result, &result)
	if result["plugin"] != "primary" {
		t.Errorf("review routed to %q, want %q", result["plugin"], "primary")
	}

	// Storage: "primary" has storage=false in ActiveComps, so it should NOT be
	// selected. The "default" plugin (user source, storage=true) should handle it.
	resp, err = router.RouteStorage(context.Background(), &Request{Method: "get", RequestID: "s1"})
	if err != nil {
		t.Fatalf("RouteStorage: %v", err)
	}
	_ = json.Unmarshal(resp.Result, &result)
	if result["plugin"] != "default" {
		t.Errorf("storage routed to %q, want %q (fallback to default)", result["plugin"], "default")
	}

	// Resources: neither plugin has resources active, should return error.
	_, err = router.RouteResource(context.Background(), &Request{Method: "list", RequestID: "r1"})
	if err == nil {
		t.Fatal("expected error: no plugin provides resources")
	}
}

func TestComponentRouterDaemonQueueReadHintSelectedOwner(t *testing.T) {
	pm := NewPluginManager()
	for name, hint := range map[string]string{"chosen": "  {opaque}  ", "other": "wrong"} {
		pm.plugins[name] = &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &Manifest{Name: name, Components: NewComponentMap(map[string]*Component{"daemon": {Enabled: true, Config: map[string]interface{}{"queue_read_hint": hint}}})}}, State: StateActive, ActiveComps: map[string]bool{"daemon": true}}
	}
	pm.ownership["daemon"] = "chosen"
	router := NewComponentRouter(pm)
	if got := router.DaemonQueueReadHint(); got != "  {opaque}  " {
		t.Fatalf("selected hint %q", got)
	}
	for _, hint := range []any{nil, 42, "", " \t\n"} {
		pm.plugins["chosen"].Discovered.Manifest.Components.Get("daemon").Config["queue_read_hint"] = hint
		if got := router.DaemonQueueReadHint(); got != "" {
			t.Fatalf("invalid hint %v: %q", hint, got)
		}
	}
	pm.plugins["chosen"].State = StateLoaded
	if got := router.DaemonQueueReadHint(); got != "" {
		t.Fatalf("used superseded hint: %q", got)
	}
}
