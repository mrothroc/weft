package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

func TestProcessRecoverySelectionActivationBoundary(t *testing.T) {
	for _, declared := range []bool{false, true} {
		pm := plugin.NewPluginManager()
		t.Cleanup(func() { _ = pm.Close() })
		var caps []plugin.CapabilityDecl
		if declared {
			caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainRecovery})
		}
		pm.InsertTestPlugin("provider", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "provider", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}, Source: plugin.SourceProject}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}, Transport: &releaseCLITransport{}})
		calls := 0
		backend := &pluginWorkerBackend{router: plugin.NewComponentRouter(pm), routeFn: func(_ context.Context, _ string, params any, _ any) error {
			calls++
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, ok := fields["process_drain_version"]; ok {
				t.Fatal("unselected request changed shipped wire")
			}
			if _, ok := fields["process_host"]; ok {
				t.Fatal("unselected request exposed recovery host")
			}
			return nil
		}}
		for _, tc := range []struct {
			method string
			params any
		}{
			{public.MethodWorkerLease, public.WorkerLeaseParams{RunContractVersion: 1}},
			{host.MethodWorkerResolveRunBinding, host.WorkerResolveRunBindingParams{RunContractVersion: 1}},
		} {
			err := backend.route(t.Context(), tc.method, tc.params, nil)
			if err == nil {
				t.Fatalf("selection=%v method=%s err=%v", declared, tc.method, err)
			}
		}
		if calls != 0 {
			t.Fatalf("selection=%v sends=%d", declared, calls)
		}
	}
}

func TestProcessRecoveryCapabilityAbsentRefusesLeaseAndResolve(t *testing.T) {
	calls := 0
	backend := &pluginWorkerBackend{routeFn: func(context.Context, string, any, any) error { calls++; return nil }}
	for _, method := range []string{public.MethodWorkerLease, host.MethodWorkerResolveRunBinding} {
		err := backend.route(t.Context(), method, public.WorkerLeaseParams{RunContractVersion: 1}, nil)
		var refusal interface{ ErrorKind() string }
		if err == nil || !errors.As(err, &refusal) || refusal.ErrorKind() != public.ErrorKindProcessDrainRequired {
			t.Fatalf("missing typed recovery capability refusal: %s %v", method, err)
		}
	}
	if calls != 0 {
		t.Fatal("capability-absent provider reached send", calls)
	}
}
