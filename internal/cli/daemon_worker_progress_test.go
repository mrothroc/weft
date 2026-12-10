package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/queuecontract"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/plugin"
)

type progressWireTransport struct {
	envelope bool
	cause    error
}

func (p *progressWireTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	if p.envelope {
		var wire *plugin.ProtocolError
		if errors.As(p.cause, &wire) {
			return &plugin.Response{Error: wire}, nil
		}
		return schedulerTestReply(req), nil
	}
	if p.cause == nil {
		return schedulerTestReply(req), nil
	}
	return &plugin.Response{}, p.cause
}
func (*progressWireTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (*progressWireTransport) Close() error { return nil }

func progressTestRouter(t *testing.T, envelope bool, cause error) *plugin.ComponentRouter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("reporter", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "reporter"}, Source: plugin.SourceProject}, Transport: &progressWireTransport{envelope: envelope, cause: cause}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	t.Cleanup(func() { _ = pm.Close() })
	return plugin.NewComponentRouter(pm)
}
func TestWorkerProgressWireOutcomes(t *testing.T) { testProgressWireOutcomes(t, false) }
func testProgressWireOutcomes(t *testing.T, lifecycle bool) {
	t.Helper()
	for _, envelope := range []bool{false, true} {
		for _, tc := range []struct{ code, want string }{{"REPORT_REFUSED", "refused"}, {"REPORT_UNAVAILABLE", "unavailable"}, {"INTERNAL", "unavailable"}, {"UNKNOWN", "unavailable"}, {"", ""}} {
			name := tc.code
			if envelope {
				name += "/envelope"
			} else {
				name += "/returned"
			}
			t.Run(name, func(t *testing.T) {
				var cause error
				if tc.code != "" {
					cause = &plugin.ProtocolError{Code: tc.code, Message: "write diagnostic"}
				}
				router := progressTestRouter(t, envelope, cause)
				var err error
				if lifecycle {
					err = newPluginLifecycleBackend(router).LogProgress(schedulerLifecycleTestContext("item"), "item", 20, "working")
				} else {
					_, source, _ := newPluginWorkerBackend(router)
					err = source.Progress(context.Background(), "token", 20, "working")
				}
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				var progress *executor.ProgressReportError
				if !errors.As(err, &progress) || progress.Outcome != tc.want || !errors.Is(err, cause) {
					t.Fatalf("wire outcome/cause lost: %v", err)
				}
			})
		}
	}
}

func schedulerLifecycleTestContext(task string) context.Context {
	return queuecontract.WithAcquisition(context.Background(), queuecontract.WorkLease{AcquisitionID: "attempt-A", Generation: "1", ProviderNamespace: "provider", RepoRoot: "/project", LeaseToken: "private-fixture-token", Item: queuecontract.WorkItem{Key: task}})
}
func schedulerTestReply(req *plugin.Request) *plugin.Response {
	if req.Method != daemonproto.MethodSchedulerLifecycleApply {
		return &plugin.Response{}
	}
	p, e := daemonproto.DecodeSchedulerLifecycleApplyParams(req.Params)
	if e != nil {
		return &plugin.Response{Error: daemonproto.Error("INVALID_PARAMS", "invalid test request")}
	}
	r := daemonproto.SchedulerLifecycleReceipt{Version: 1, AcquisitionID: p.Acquisition.AcquisitionID, TaskID: p.Acquisition.TaskID, ProviderNamespace: p.Acquisition.ProviderNamespace, AppliedGeneration: p.Acquisition.Lease.Generation, Kind: p.Command.Kind, EffectID: p.EffectID, CommandDigest: p.CommandDigest, Result: "applied", AcknowledgedAt: time.Now().UTC()}
	if p.Command.Kind == "workflow_state" {
		r.State = p.Command.State
	}
	raw, _ := json.Marshal(daemonproto.SchedulerLifecycleApplyResult{Version: 1, Acquisition: p.Acquisition, Receipt: r})
	return &plugin.Response{Result: raw}
}
