package cli

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/plugin"
)

type entryWireTransport struct {
	progressWireTransport
	request *plugin.Request
	result  json.RawMessage
}

func (p *entryWireTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	p.request = req
	if req.Method == daemonproto.MethodSchedulerLifecycleApply && string(p.result) == `{"state":"working"}` {
		return schedulerTestReply(req), nil
	}
	return &plugin.Response{Result: p.result}, nil
}
func TestWorkflowStateWireEchoAndRequest(t *testing.T) {
	for _, lifecycle := range []bool{false, true} {
		for _, echo := range []string{`{"state":"working"}`, `{}`, `null`, `{"state":"wrong"}`} {
			t.Run(echo+map[bool]string{false: "/worker", true: "/lifecycle"}[lifecycle], func(t *testing.T) {
				wire := &entryWireTransport{result: json.RawMessage(echo)}
				pm := plugin.NewPluginManager()
				pm.InsertTestPlugin("entry", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "entry"}, Source: plugin.SourceProject}, Transport: wire, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
				t.Cleanup(func() { _ = pm.Close() })
				router := plugin.NewComponentRouter(pm)
				var reporter executor.WorkflowStateReporter = &pluginWorkerBackend{router: router}
				method, key := daemonproto.MethodWorkerWorkflowState, "lease_token"
				if lifecycle {
					reporter = newPluginLifecycleBackend(router)
					method, key = daemonproto.MethodSchedulerLifecycleApply, "id"
				}
				ctx := context.Background()
				if lifecycle {
					ctx = schedulerLifecycleTestContext("opaque")
				}
				err := reporter.EnterWorkflowState(ctx, "opaque", "before", "working")
				if echo == `{"state":"working"}` {
					if err != nil {
						t.Fatal(err)
					}
				} else {
					var report *executor.ProgressReportError
					if !errors.As(err, &report) || report.Outcome != "unavailable" {
						t.Fatalf("missing/mismatched echo accepted: %v", err)
					}
				}
				if wire.request.Method != method {
					t.Errorf("method=%s want %s", wire.request.Method, method)
				}
				if lifecycle {
					p, e := daemonproto.DecodeSchedulerLifecycleApplyParams(wire.request.Params)
					if e != nil || p.Acquisition.TaskID != "opaque" || *p.Command.State != "working" || *p.Command.From != "before" {
						t.Fatalf("request=%s err=%v", wire.request.Params, e)
					}
					return
				}
				var params map[string]string
				if err := json.Unmarshal(wire.request.Params, &params); err != nil {
					t.Fatal(err)
				}
				if len(params) != 3 || params[key] != "opaque" || params["state"] != "working" || params["from"] != "before" {
					t.Errorf("request=%v", params)
				}
			})
		}
	}
}
func TestWorkflowStateMissingMethodFailsClosed(t *testing.T) {
	for _, lifecycle := range []bool{false, true} {
		for _, code := range []string{"NOT_FOUND", "INVALID_PARAMS", "REPORT_REFUSED", "REPORT_UNAVAILABLE", "INTERNAL"} {
			t.Run(code+map[bool]string{false: "/worker", true: "/lifecycle"}[lifecycle], func(t *testing.T) {
				cause := &plugin.ProtocolError{Code: code, Message: "entry method missing or rejected"}
				router := progressTestRouter(t, true, cause)
				var reporter executor.WorkflowStateReporter = &pluginWorkerBackend{router: router}
				if lifecycle {
					reporter = newPluginLifecycleBackend(router)
				}
				ctx := context.Background()
				if lifecycle {
					ctx = schedulerLifecycleTestContext("opaque")
				}
				err := reporter.EnterWorkflowState(ctx, "opaque", "before", "working")
				want := "unavailable"
				if code == "REPORT_REFUSED" {
					want = "refused"
				}
				var report *executor.ProgressReportError
				if !errors.As(err, &report) || report.Outcome != want || !errors.Is(err, cause) {
					t.Fatalf("missing/rejected method must fail closed as %s, got %v", want, err)
				}
			})
		}
	}
}
