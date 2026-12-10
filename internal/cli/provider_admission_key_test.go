package cli

import (
	"context"
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type keyWireTransport struct {
	*progressWireTransport
	result                             json.RawMessage
	providerVersion, grants, requested int
}

func (p *keyWireTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	var params daemonproto.WorkerLeaseParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return nil, err
	}
	p.requested = params.RunContractVersion
	if params.RunContractVersion > p.providerVersion {
		return &plugin.Response{Error: daemonproto.Error(daemonproto.CodeInvalidParams, "unsupported worker run contract")}, nil
	}
	p.grants++
	return &plugin.Response{Result: p.result}, nil
}
func TestProviderAdmissionKeyWorkerRoute(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	for _, tc := range []struct {
		name                                       string
		hostVersion, providerVersion, replyVersion int
		refuse                                     bool
	}{{"old-peer-refuses", 2, 1, 1, true}, {"current-accepts-old", 2, 2, 1, false}, {"current-v2", 2, 2, 2, false}, {"undeclared-v2-refused", 1, 2, 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			ref := executor.LeaseRef{Token: "token-fixture", Generation: "grant-fixture"}
			run := executor.RunBinding{RunID: "run-fixture", Attempt: 1, Placement: "pool", DispatchedAt: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC), Lease: ref}
			if tc.replyVersion == 2 {
				run.ProviderAdmissionKey = "opaque-key"
			}
			raw, err := json.Marshal(daemonproto.WorkerLeaseResult{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(), RunContractVersion: tc.replyVersion, Run: run, TaskID: "item-fixture", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, ExecutionID: "execution-fixture"})
			if err != nil {
				t.Fatal(err)
			}
			transport := &keyWireTransport{progressWireTransport: &progressWireTransport{}, result: raw, providerVersion: tc.providerVersion}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("binding-fixture", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "binding-fixture", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: daemonproto.CapabilityProcessDrainRecovery}}}})}, Source: plugin.SourceProject}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
			t.Cleanup(func() { _ = pm.Close() })
			backend := &pluginWorkerBackend{router: plugin.NewComponentRouter(pm)}
			var out daemonproto.WorkerLeaseResult
			err = backend.route(t.Context(), daemonproto.MethodWorkerLease, daemonproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(), RunContractVersion: tc.hostVersion}, &out)
			if (err != nil) != tc.refuse {
				t.Fatalf("negotiated route: %v", err)
			}
			if tc.providerVersion == 1 && transport.grants != 0 {
				t.Fatal("old peer allocated before contract refusal")
			}
			if !tc.refuse && !out.Run.Equal(run) {
				t.Fatal("host changed provider binding")
			}
		})
	}
}
func TestProviderAdmissionKeyWorkerDeclaresV2(t *testing.T) {
	called := false
	b := &pluginWorkerBackend{router: processRecoveryFixtureRouter(t), routeFn: func(_ context.Context, method string, in, out any) error {
		called = true
		if method != daemonproto.MethodWorkerLease || in.(daemonproto.WorkerLeaseParams).RunContractVersion != 2 {
			t.Fatal("worker did not declare v2 before acquisition")
		}
		return nil
	}}
	_, _ = b.LeaseTask(t.Context())
	if !called {
		t.Fatal("lease declaration was not sent")
	}
}
