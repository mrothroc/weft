package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func pinnedRouterTestManager(t *testing.T, component string) *PluginManager {
	t.Helper()
	pm := NewPluginManager()
	transport := NewEmbeddedTransport()
	t.Cleanup(func() { _ = transport.Close() })
	if err := transport.RegisterHandler(component, "probe", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}); err != nil {
		t.Fatal(err)
	}
	pm.LoadEmbeddedWithTransport(&Manifest{
		Name: "component-provider", Transport: "embedded", ConsumesLocalStore: true,
		Components: NewComponentMap(map[string]*Component{
			component: {Enabled: true, Config: map[string]interface{}{"queue_read_hint": "selected hint"}},
		}),
	}, transport)
	return pm
}

func TestComponentRouter_InactivePinnedBindingHasNoProvider(t *testing.T) {
	for _, component := range []string{"daemon", "storage"} {
		t.Run(component, func(t *testing.T) {
			pm := pinnedRouterTestManager(t, component)
			pm.ownership[component] = "component-provider"
			pm.plugins["component-provider"].State = StateLoaded
			binding := pm.ComponentBindings(component)[0]
			if binding.active || binding.provider == nil || binding.Owner != "component-provider" {
				t.Fatalf("expected captured inactive owner with provider, got %+v", binding)
			}
			if err := binding.Validate(); err == nil {
				t.Fatal("inactive binding unexpectedly passed validation")
			}
			router := NewPinnedComponentRouter(NewComponentRouter(pm), []ComponentBinding{binding}, func(string) error {
				return binding.Validate()
			})
			if router.HasComponentProvider(component) {
				t.Fatal("inactive pinned binding reported a provider")
			}
			if got := router.findProvider(component); got != nil {
				t.Fatalf("findProvider = %p, want nil for inactive pinned binding", got)
			}
			if component == "daemon" {
				if got := router.DaemonProviderName(); got != binding.Owner {
					t.Fatalf("inactive diagnostic owner = %q, want %q", got, binding.Owner)
				}
				if got := router.DaemonQueueReadHint(); got != "" {
					t.Fatalf("inactive daemon hint = %q, want empty", got)
				}
			} else if router.StorageProviderName() != "" || router.StorageProviderTransport() != "" || router.StorageProviderConsumesLocalStore() {
				t.Fatal("storage probes advertised inactive pinned provider")
			}
		})
	}
}

func TestComponentRouter_NilPinnedValidatorFailsClosed(t *testing.T) {
	for _, active := range []bool{true, false} {
		t.Run(fmt.Sprintf("active=%t", active), func(t *testing.T) {
			pm := pinnedRouterTestManager(t, "daemon")
			bindings := pm.ComponentBindings("daemon")
			if !active {
				bindings = []ComponentBinding{{Component: "daemon"}}
			}
			router := NewPinnedComponentRouter(NewComponentRouter(pm), bindings, nil)
			resp, err := router.RouteComponent(context.Background(), "daemon", &Request{Method: "probe"})
			if resp != nil || err == nil || !strings.Contains(err.Error(), "validator is unavailable") {
				t.Fatalf("nil pinned validator response = %v, error = %v; want validation refusal", resp, err)
			}
			if err := router.ValidateBindings("daemon"); err == nil || !strings.Contains(err.Error(), "validator is unavailable") {
				t.Fatalf("ValidateBindings with nil pinned validator = %v, want refusal", err)
			}
		})
	}
	if err := NewComponentRouter(NewPluginManager()).ValidateBindings("daemon"); err != nil {
		t.Fatalf("unpinned catalog validation = %v, want nil", err)
	}
	var absent *ComponentRouter
	if err := absent.ValidateBindings("daemon"); err != nil {
		t.Fatalf("nil router validation = %v, want nil", err)
	}
}

func TestComponentRouter_InactivePinnedRouteMatchesUnownedRefusal(t *testing.T) {
	const want = `no active plugin provides component "daemon"`
	for _, owned := range []bool{false, true} {
		t.Run(fmt.Sprintf("owned=%t", owned), func(t *testing.T) {
			pm := pinnedRouterTestManager(t, "daemon")
			binding := ComponentBinding{Component: "daemon"}
			if owned {
				pm.ownership["daemon"] = "component-provider"
				pm.plugins["component-provider"].State = StateLoaded
				binding = pm.ComponentBindings("daemon")[0]
			} else if err := binding.Validate(); err != nil {
				t.Fatalf("absent binding should pass its own validation: %v", err)
			}
			if binding.active {
				t.Fatal("fixture must be inactive")
			}
			router := NewPinnedComponentRouter(NewComponentRouter(pm), []ComponentBinding{binding}, func(string) error { return nil })
			resp, err := router.RouteComponent(context.Background(), "daemon", &Request{Method: "probe"})
			if resp != nil || err == nil || err.Error() != want {
				t.Fatalf("inactive pinned route response = %v, error = %v; want %q", resp, err, want)
			}
		})
	}
	resp, err := NewComponentRouter(NewPluginManager()).RouteComponent(context.Background(), "daemon", &Request{Method: "probe"})
	if resp != nil || err == nil || err.Error() != want {
		t.Fatalf("unowned route response = %v, error = %v; want %q", resp, err, want)
	}
}

func TestComponentRouter_PinnedValidationPrecedesInactiveRefusal(t *testing.T) {
	pm := pinnedRouterTestManager(t, "daemon")
	refusal := errors.New("binding scope changed")
	router := NewPinnedComponentRouter(NewComponentRouter(pm), []ComponentBinding{{Component: "daemon"}}, func(string) error { return refusal })
	if resp, err := router.RouteComponent(context.Background(), "daemon", &Request{Method: "probe"}); resp != nil || !errors.Is(err, refusal) {
		t.Fatalf("inactive route response = %v, error = %v; want validator refusal", resp, err)
	}
}

func TestComponentRouter_ActivePinnedRoute(t *testing.T) {
	pm := pinnedRouterTestManager(t, "daemon")
	bindings := pm.ComponentBindings("daemon")
	calls := 0
	router := NewPinnedComponentRouter(NewComponentRouter(pm), bindings, func(string) error {
		calls++
		return nil
	})
	if !router.HasComponentProvider("daemon") || router.findProvider("daemon") != bindings[0].provider || router.DaemonQueueReadHint() != "selected hint" {
		t.Fatal("active pinned provider unavailable")
	}
	if resp, err := router.RouteComponent(context.Background(), "daemon", &Request{Method: "probe"}); err != nil || resp == nil || calls != 1 {
		t.Fatalf("active route response = %v, error = %v, validation calls = %d", resp, err, calls)
	}
}

func TestComponentRouter_NilProviderAccessorsReturnEmpty(t *testing.T) {
	var router *ComponentRouter
	for name, accessor := range map[string]func() string{
		"DaemonProviderName": router.DaemonProviderName, "DaemonQueueReadHint": router.DaemonQueueReadHint,
		"StorageProviderName": router.StorageProviderName, "StorageProviderTransport": router.StorageProviderTransport,
	} {
		t.Run(name, func(t *testing.T) {
			if got := accessor(); got != "" {
				t.Fatalf("nil receiver accessor = %q, want empty", got)
			}
		})
	}
	if router.StorageProviderConsumesLocalStore() {
		t.Fatal("nil receiver advertised a provider")
	}
	if component, ok := router.ComponentForCapability("opaque"); component != "" || ok {
		t.Fatalf("nil receiver capability = %q, %t", component, ok)
	}
	if gate, ok := router.ReviewGateForType("opaque"); gate != "" || ok {
		t.Fatalf("nil receiver gate = %q, %t", gate, ok)
	}
}
