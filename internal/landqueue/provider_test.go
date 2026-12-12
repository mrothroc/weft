package landqueue

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

type landSettlementProbe struct {
	calls   []string
	missing bool
}

func (p *landSettlementProbe) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	p.calls = append(p.calls, req.Component+"/"+req.Method)
	if p.missing {
		return &plugin.Response{Error: &transport.ProtocolError{
			Code: transport.ProtocolCodeNotFound, Message: "settlement handler absent",
			Details: map[string]any{wire.ErrorKindDetailKey: wire.ErrorKindMethodNotFound},
		}}, nil
	}
	input, err := wire.DecodeLandSettlementRequest(req.Params)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(wire.LandSettlementResponse{
		Scope: input.Scope, ItemKey: input.ItemKey, OperationID: input.OperationID, Disposition: "applied",
	})
	return &plugin.Response{Result: body}, err
}

func (*landSettlementProbe) Listen(context.Context) <-chan plugin.Message { return nil }
func (*landSettlementProbe) Close() error                                 { return nil }

func TestLandSettlementReportsAdvertisedMethodUnavailable(t *testing.T) {
	dir, j := holdQueue(t)
	pm := plugin.NewPluginManager()
	t.Cleanup(func() { _ = pm.Close() })
	storage, gates := &landSettlementProbe{missing: true}, &landSettlementProbe{}
	for _, f := range []struct {
		component string
		probe     *landSettlementProbe
	}{{"storage", storage}, {"gates", gates}} {
		decl := &plugin.Component{Enabled: true}
		if f.component == "storage" {
			decl.Capabilities = []plugin.CapabilityDecl{{Name: wire.LandSettlementCapability, Trust: "local"}}
		}
		pm.InsertTestPlugin(f.component, &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceBundled, Manifest: &plugin.Manifest{
				Name: f.component, Transport: "stdio", Components: plugin.NewComponentMap(map[string]*plugin.Component{f.component: decl}),
			}},
			Transport: f.probe, State: plugin.StateActive, ActiveComps: map[string]bool{f.component: true},
		})
	}
	if _, err := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); err != nil {
		t.Fatal(err)
	}
	router := plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(pm), pm.ComponentBindings("storage", "gates"), func(string) error { return nil })
	git := &queueGit{target: strings.Repeat("4", 40)}
	c := Coordinator{Identity: Identity{Storage: "fixture-storage"}, Git: git, Verifier: queueGreen{}, Ports: Ports{
		Admit: admitFixture, Settle: SettlementClient{Router: router}.Settle,
	}}
	report := c.Run(t.Context(), dir, j)
	if report.Outcome != Stopped || report.Reason != ProviderUnavailable || report.Failure == nil ||
		report.Failure.ProviderCode != transport.ProtocolCodeNotFound || report.Failure.ProviderReason != wire.ErrorKindMethodNotFound ||
		!strings.Contains(report.Failure.Detail, wire.LandSettlementCapability) ||
		!strings.Contains(report.Failure.NextStep, "compatible installation") {
		t.Fatalf("missing advertised method: %+v, failure=%+v", report, report.Failure)
	}
	resume, err := readJournal(dir, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	entry := resume.Items[0]
	if !entry.Confirmed || entry.Receipt == nil || entry.Settlement != nil || len(git.applied) != 1 {
		t.Fatalf("missing advertised method did not retain a pending confirmed write: %+v", entry)
	}
	storage.missing = false
	report = c.Run(t.Context(), dir, resume)
	if report.Outcome != AllLanded || resume.Items[0].Settlement == nil || len(git.applied) != 1 ||
		!slices.Equal(storage.calls, []string{"storage/" + wire.MethodLandSettle, "storage/" + wire.MethodLandSettle}) || len(gates.calls) != 0 {
		t.Fatalf("settlement retry: %+v storage=%v gates=%v applies=%v", report, storage.calls, gates.calls, git.applied)
	}
}
