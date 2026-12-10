//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type entryRefusalTransport struct {
	characterizationDaemonTransport
	send func(*plugin.Request) (*plugin.Response, error)
}

func (tr *entryRefusalTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	return tr.send(req)
}

func TestWorkerEntryRefusalWireAndPermit(t *testing.T) {
	for _, arm := range []struct {
		name       string
		recovery   bool
		emptyProof bool
		optIn      bool
	}{
		{name: "older_provider", recovery: true},
		{name: "missing_recovery", optIn: true},
		{name: "opted_in", recovery: true, optIn: true, emptyProof: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			run := wireRun("fixture-lease-token")
			lease := executor.TaskLease{Run: run, TaskID: "item", ExecutionID: "fixture-execution", LeaseToken: run.Lease.Token, LeaseGeneration: run.Lease.Generation, LeaseTimeout: time.Minute,
				RequiredEngine: "fixture", TaskSpec: []byte(`{}`), Workflow: &executor.WorkflowSpec{ProcessYAML: workerObserverWorkflow}}
			now := time.Now().UTC()
			var failRequests []json.RawMessage
			tr := &entryRefusalTransport{send: func(req *plugin.Request) (*plugin.Response, error) {
				switch req.Method {
				case public.MethodWorkerRenew:
					data, err := json.Marshal(worker.LeaseRenewal{Lease: run.Lease, ServerTime: now, ExpiresAt: now.Add(time.Minute)})
					return &plugin.Response{Result: data}, err
				case host.MethodWorkerAck:
					return &plugin.Response{Result: json.RawMessage(`{}`)}, nil
				case public.MethodWorkerWorkflowState:
					return &plugin.Response{Error: public.Error(host.CodeReportRefused, "fixture refused state entry")}, nil
				case public.MethodWorkerFail:
					failRequests = append(failRequests, req.Params)
					return &plugin.Response{Result: json.RawMessage(`{}`)}, nil
				default:
					return nil, errors.New("unexpected worker method " + req.Method)
				}
			}}
			caps := []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainHold}}
			if arm.recovery {
				caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainRecovery})
			}
			if arm.optIn {
				caps = append(caps, plugin.CapabilityDecl{Name: public.CapabilityProcessDrainNoEngineLaunch})
			}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin("fixture", &plugin.ManagedPlugin{
				Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "fixture", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: caps}})}},
				Transport:  tr, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true},
			})
			authority, source, _ := newPluginWorkerBackend(plugin.NewComponentRouter(pm))
			runner := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: source, Provisioner: inventoryLeaseProvisioner{root: t.TempDir()},
				EngineFactory: func(string) (executor.RuntimeEngine, error) { return &workerObserverEngine{}, nil }})
			released := 0
			out, err := runner.RunOnce(t.Context(), worker.RunInput{Lease: lease, Authority: authority, RenewalCadence: 10 * time.Second, NextSequence: 1, ResultExpectation: "observational", Release: func() { released++ }})
			if err == nil || !strings.Contains(err.Error(), "PROGRESS_REPORT_REFUSED") || !out.Terminal.Confirmed || len(failRequests) != 1 {
				t.Fatalf("expected one confirmed Fail: receipt=%+v reports=%d err=%v", out.Terminal, len(failRequests), err)
			}
			params, err := public.DecodeWorkerFailParams(failRequests[0])
			if err != nil || params.ProcessDrain == nil || params.ProcessDrain.Evidence == nil || len(params.ProcessDrain.Evidence) != 0 {
				t.Fatalf("missing empty wire evidence: %v %v", params.ProcessDrain, err)
			}
			wantState, wantReason, wantRelease := "unknown", "process_drain_unconfirmed", 0
			if arm.emptyProof {
				wantState, wantReason, wantRelease = "proven_drained", executor.DrainReasonNoEngineLaunch, 1
			}
			if d := params.ProcessDrain; d.State != wantState || d.Reason != wantReason || released != wantRelease {
				t.Fatalf("wire drain=%+v permit releases=%d, want %s/%s and %d releases", d, released, wantState, wantReason, wantRelease)
			}
		})
	}
}
