package plugin

import (
	"context"
	"encoding/json"
	"testing"
)

// TestComponentRouterNilContract applies the documented nil-router contract to
// every exported ComponentRouter method for both a nil receiver and a router
// whose manager is nil. None of these calls may panic; each must report the
// absent router as having no providers or bindings.
func TestComponentRouterNilContract(t *testing.T) {
	routers := map[string]*ComponentRouter{
		"nil-receiver": nil,
		"nil-manager":  NewComponentRouter(nil),
	}
	for name, router := range routers {
		t.Run(name, func(t *testing.T) {
			if router.IsPinned() {
				t.Fatal("nil-contract router reported pinned")
			}
			if router.Manager() != nil {
				t.Fatal("nil-contract router returned a manager")
			}
			if got := router.Binding("daemon"); got.Component != "daemon" || got.Owner != "" || got.active {
				t.Fatalf("Binding = %+v, want zero binding for daemon", got)
			}
			if err := router.ValidateBindings("daemon"); err != nil {
				t.Fatalf("ValidateBindings = %v, want nil", err)
			}
			router.WatchBindingChanges() // must be a no-op, not a dereference

			ctx := context.Background()
			req := &Request{Type: TypeRequest, Method: "probe", Component: "daemon"}
			for method, route := range map[string]func() (*Response, error){
				"RouteComponent": func() (*Response, error) { return router.RouteComponent(ctx, "daemon", req) },
				"RouteReview":    func() (*Response, error) { return router.RouteReview(ctx, req) },
				"RouteResource":  func() (*Response, error) { return router.RouteResource(ctx, req) },
				"RouteStorage":   func() (*Response, error) { return router.RouteStorage(ctx, req) },
				"RouteQuest":     func() (*Response, error) { return router.RouteQuest(ctx, req) },
				"RouteWorkspace": func() (*Response, error) { return router.RouteWorkspace(ctx, req) },
				"RouteEscalation": func() (*Response, error) {
					return router.RouteEscalation(ctx, req)
				},
				"RouteMeta":   func() (*Response, error) { return router.RouteMeta(ctx, req) },
				"RouteEntity": func() (*Response, error) { return router.RouteEntity(ctx, req) },
				"RouteAuth":   func() (*Response, error) { return router.RouteAuth(ctx, req) },
				"RouteDaemon": func() (*Response, error) { return router.RouteDaemon(ctx, req) },
			} {
				resp, err := route()
				if resp != nil || err == nil {
					t.Fatalf("%s = (%v, %v), want nil response and missing-provider error", method, resp, err)
				}
			}

			for method, has := range map[string]func() bool{
				"HasComponentProvider": func() bool { return router.HasComponentProvider("daemon") },
				"HasReviewProvider":    router.HasReviewProvider,
				"HasResourceProvider":  router.HasResourceProvider,
				"HasStorageProvider":   router.HasStorageProvider,
				"HasQuestProvider":     router.HasQuestProvider,
				"HasWorkspaceProvider": router.HasWorkspaceProvider,
				"HasEscalationProvider": func() bool {
					return router.HasEscalationProvider()
				},
				"HasMetaProvider": router.HasMetaProvider,
				"HasEntityProvider": func() bool {
					return router.HasEntityProvider()
				},
				"HasAuthProvider":   router.HasAuthProvider,
				"HasDaemonProvider": router.HasDaemonProvider,
			} {
				if has() {
					t.Fatalf("%s = true, want false", method)
				}
			}
			if got, ok := router.ComponentForCapability("opaque"); got != "" || ok {
				t.Fatalf("ComponentForCapability = (%q, %t), want zero", got, ok)
			}
			if got, ok := router.ReviewGateForType("code"); got != "" || ok {
				t.Fatalf("ReviewGateForType = (%q, %t), want zero", got, ok)
			}
			for method, get := range map[string]func() string{
				"StorageProviderTransport": router.StorageProviderTransport,
				"StorageProviderName":      router.StorageProviderName,
				"DaemonProviderName":       router.DaemonProviderName,
				"DaemonQueueReadHint":      router.DaemonQueueReadHint,
			} {
				if got := get(); got != "" {
					t.Fatalf("%s = %q, want empty", method, got)
				}
			}
			if router.StorageProviderConsumesLocalStore() {
				t.Fatal("StorageProviderConsumesLocalStore = true, want false")
			}
			if name, status := router.StorageProviderProcess(); name != "" || status != (ProcessStatus{}) {
				t.Fatalf("StorageProviderProcess = (%q, %+v), want zero", name, status)
			}
			if router.OwnerDeclaresGate("gates", "code") {
				t.Fatal("OwnerDeclaresGate = true, want false")
			}
			if got := router.WorkerGateDeclaration("code"); got.Name != "code" || got.Source != "" || got.EvaluationTimeout != 0 || got.WorkerContext != nil {
				t.Fatalf("WorkerGateDeclaration = %+v, want only name", got)
			}
			if err := router.ValidateTaskWorkflow(ctx, "default", "process: default"); err == nil {
				t.Fatal("ValidateTaskWorkflow = nil, want missing-provider refusal")
			}
			authorityCall := router.AdhocAuthorityCall(nil, "", func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
				t.Fatal("nil-contract AdhocAuthorityCall invoked provider call")
				return nil, nil
			})
			if _, err := authorityCall(ctx, "probe", nil); err == nil {
				t.Fatal("AdhocAuthorityCall = nil error, want refusal")
			}
			if got := router.findProvider("daemon"); got != nil {
				t.Fatalf("findProvider = %p, want nil", got)
			}
		})
	}
}

func TestComponentRouterNilManagerPinnedStillHasNoProvider(t *testing.T) {
	binding := ComponentBinding{Component: "daemon", Owner: "provider", active: true}
	router := NewPinnedComponentRouter(NewComponentRouter(nil), []ComponentBinding{binding}, func(string) error { return nil })
	if router == nil {
		t.Fatal("NewPinnedComponentRouter returned nil for non-nil router")
	}
	if router.HasDaemonProvider() || router.DaemonProviderName() != "" {
		t.Fatal("pinned router with nil manager advertised a provider")
	}
	if resp, err := router.RouteDaemon(context.Background(), &Request{Method: "probe"}); resp != nil || err == nil {
		t.Fatalf("RouteDaemon = (%v, %v), want missing-provider error", resp, err)
	}
}
