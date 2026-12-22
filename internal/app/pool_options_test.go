package app

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

type optionsTransport struct {
	*characterizationAppTransport
	ledger  *receiptprovider.Provider
	methods []string
	sent    json.RawMessage
}

func (p *optionsTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	p.methods = append(p.methods, req.Method)
	var raw json.RawMessage
	var err error
	if req.Method == "resolve_pool_options" {
		raw = json.RawMessage(`{"version":1,"provider_options":{"extra":"A"}}`)
	} else {
		if req.Method == "enqueue" {
			p.sent = slices.Clone(req.Params)
		}
		raw, err = p.ledger.Invoke(ctx, req.Method, req.Params)
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: raw}, err
}

func TestPoolOptionsMixedVersions(t *testing.T) {
	for _, declared := range []bool{false, true} {
		root := characterizationAppIsolation(t)
		pm, router, provider := bindingFixture(t, root, true)
		owner, _ := pm.GetPlugin(provider.tag)
		tr := &optionsTransport{characterizationAppTransport: provider, ledger: receiptprovider.New(receiptprovider.Hooks{})}
		owner.Transport = tr
		component := owner.Discovered.Manifest.Components.Get("daemon")
		capability := plugin.CapabilityDecl{Name: "daemon:resolve-pool-options-v1", Category: "execution", Trust: "cloud"}
		if declared {
			component.Capabilities = append(component.Capabilities, capability)
		} else {
			capability.Name += "-other"
			component.Capabilities = append(component.Capabilities, capability)
		}
		b := resolveBindingFixture(t, root, router)
		svc := dispatch.NewService(dispatch.Deps{ProjectRoot: root, Enqueuer: b.Deps.Enqueuer, ProcessResolver: fixtureresolver.New(t)})
		p, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Workflow: "simple-pipeline", Executor: "engine", AdmissionKey: "key"}, dispatch.ConfigSnapshot{})
		if err != nil {
			t.Fatal(err, tr.methods)
		}
		if _, err = p.Submit(t.Context()); err != nil {
			t.Fatal(err, tr.methods)
		}
		t.Log(declared, tr.methods)
		want := declared && os.Getenv("WEFT_TEST_PRE_OPTIONS_HOST") != "1"
		trace := strings.Fields("run_contract run_contract dispatch_lifecycle_contract run_contract dispatch_lifecycle_contract dispatch_lifecycle_contract work_session_reserve run_contract dispatch_lifecycle_contract dispatch_lifecycle_contract run_contract dispatch_lifecycle_open dispatch_lifecycle_read enqueue dispatch_lifecycle_read")
		if want {
			trace = append([]string{"resolve_pool_options"}, trace...)
		}
		if !slices.Equal(tr.methods, trace) || len(tr.sent) == 0 || bytes.Contains(tr.sent, []byte(`"provider_options":{"extra":"A"}`)) != want {
			t.Fatalf("want resolver=%v, calls=%v", want, tr.methods)
		}
	}
}
