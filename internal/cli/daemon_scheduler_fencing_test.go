package cli

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"

	"wefthq.dev/weft/internal/plugin"
)

type schedulerContractWire struct {
	progressWireTransport
	unsupported bool
	methods     []string
}

func (w *schedulerContractWire) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	w.methods = append(w.methods, req.Method)
	if cb := plugin.ProgressFromContext(ctx); cb != nil {
		cb("private-fixture-token")
	}
	if req.Method == daemonproto.MethodSchedulerLifecycleContract {
		if w.unsupported {
			return &plugin.Response{Error: daemonproto.Error("METHOD_NOT_SUPPORTED", "private-fixture-token")}, nil
		}
		raw, _ := json.Marshal(daemonproto.SchedulerLifecycleContractResult{Version: 1, Contract: "scheduler-acquisition-effects-v1", ProviderNamespace: "provider", LeaseIdentity: "token-generation-v1", Receipts: "atomic-effect-v1", Progress: "acquisition-bound-v1", Retention: "authority-lifetime"})
		return &plugin.Response{Result: raw}, nil
	}
	a := daemonproto.SchedulerAcquisition{AcquisitionID: "A", TaskID: "task", RepoRoot: "/project", ProviderNamespace: "provider", Lease: daemonproto.SchedulerLeaseRef{Token: "private-fixture-token", Generation: "1"}}
	raw, _ := json.Marshal(daemonproto.SchedulerWorkLease{Version: 1, Acquisition: a, LeaseToken: a.Lease.Token, Item: daemonproto.WorkItem{Key: "task", Payload: json.RawMessage(`{}`)}, ExpiresAt: time.Now().UTC().Add(time.Minute), Attempt: 1})
	return &plugin.Response{Result: raw}, nil
}
func TestSchedulerFencing_NegotiationPrecedesGrant(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(map[bool]string{false: "supported", true: "old_peer"}[old], func(t *testing.T) {
			wire := &schedulerContractWire{unsupported: old}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("scheduler", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "scheduler"}, Source: plugin.SourceProject}, Transport: wire, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			t.Cleanup(func() { _ = pm.Close() })
			b := newPluginSchedulerBackend(plugin.NewComponentRouter(pm))
			progress := ""
			ctx := plugin.WithProgress(t.Context(), func(text string) { progress += text })
			lease, e := b.Lease(ctx, daemon.FrontierWindow{})
			if e != nil && strings.Contains(e.Error(), "private-fixture-token") {
				t.Fatal("scheduler preflight error exposed private control diagnostic")
			}
			if progress == "" || strings.Contains(progress, "private-fixture-token") {
				t.Fatal("scheduler control request exposed private progress", progress)
			}
			if old {
				if e == nil || len(wire.methods) != 1 || wire.methods[0] != daemonproto.MethodSchedulerLifecycleContract {
					t.Fatal("old peer reached grant/execution before negotiation", wire.methods, e)
				}
			} else {
				if e != nil || lease.AcquisitionID != "A" || lease.Generation != "1" || len(wire.methods) != 2 || wire.methods[0] != daemonproto.MethodSchedulerLifecycleContract || wire.methods[1] != daemonproto.MethodSchedulerLease {
					t.Fatal("negotiated acquisition not preserved", wire.methods, e)
				}
			}
		})
	}
}
