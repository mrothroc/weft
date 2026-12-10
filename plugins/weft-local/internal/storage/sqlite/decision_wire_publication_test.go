package sqlite_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

type nativeAuditProof struct{}
type nativeWireHistory struct{}

func (nativeWireHistory) AuthorizeDecisionHistory(ctx context.Context, _ public.OutsideDecisionSource) error {
	if ctx.Value(nativeAuditProof{}) != true {
		return public.ErrorWithKind("CONFLICT", "current audit reader required", public.ErrorKindLifecycleFenced)
	}
	return nil
}
func TestNativeDecisionWirePublicationAndIndependentHistory(t *testing.T) {
	native, leaser, publish, selection, bound := sqlite.PublicationFixtureForTest(t)
	ctx := t.Context()
	f := &nativeSettlementFixture{store: native.SQLiteStore, native: native, root: native.WorkflowProjectRoot(), namespace: publish.ExpectedProviderNamespace}
	p, b := nativePublicationProfile(t, f)
	b.Worker = leaser
	b.History = nativeWireHistory{}
	r := pluginserver.NewRegistry()
	if err := pluginserver.RegisterInactiveNativeDecisionProfile(r, p, b); err != nil {
		t.Fatal(err)
	}
	// Return the fixture grant, then obtain authority through the registered
	// worker handlers. No server context is supplied by this RPC caller.
	if err := leaser.ConfigureLeaseClock(time.Minute, time.Now); err != nil {
		t.Fatal(err)
	}
	if err := leaser.DeclineLease(bound, publish.Authority.Worker.Lease); err != nil {
		t.Fatal(err)
	}
	invoke := func(method string, params any) json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, err := r.HandleRequest(ctx, "native-worker", host.ComponentDaemon, method, raw)
		if err != nil {
			t.Fatal(method, err)
		}
		return out
	}
	invoke(host.MethodWorkerRegister, host.WorkerRegisterParams{Identity: worker.WorkerIdentity{WorkerID: "owner", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: f.root}}})
	processHost, err := procidentity.ProcessHostIdentity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := public.DecodeWorkerLease(invoke(public.MethodWorkerLease, public.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processHost, RunContractVersion: 2}))
	if err != nil || lease.ExecutionID == "" {
		t.Fatal("registered grant", err)
	}
	a := selection.Authority.Worker
	a.Run, a.ExecutionID, a.Lease, a.LeaseToken = lease.Run, lease.ExecutionID, lease.Run.Lease, lease.LeaseToken
	a.Source.Attempt, a.Source.ExecutionID, a.Source.LeaseGeneration = lease.Run.Attempt, lease.ExecutionID, lease.Run.Lease.Generation
	a.Source.LeaseReferenceDigest, err = public.OutsideDecisionLeaseDigest(f.namespace, a.Lease)
	if err != nil {
		t.Fatal(err)
	}
	publish.Authority = selection.Authority
	sourceForDigest := public.OutsideDecisionSourceFromWorker(a.Source)
	publish.RequestDigest, err = public.OutsideDecisionPublicationDigest(sourceForDigest, publish.OutcomeID, publish.SelectedEventID, publish.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := executor.DecodeOutsideDecisionSelected(selection.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	selected.RequestDigest = publish.RequestDigest
	selected.SourceBinding, err = json.Marshal(sourceForDigest)
	if err != nil {
		t.Fatal(err)
	}
	selection.Event.Payload, err = json.Marshal(selected)
	if err != nil {
		t.Fatal(err)
	}
	selection.Event.Attempt, selection.Event.LeaseGeneration = lease.Run.Attempt, lease.Run.Lease.Generation
	selection.PublicationDigest = publish.RequestDigest
	selection.EventDigest, err = public.OutsideDecisionEventDigest(selection.Event)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewProtocolDecisionBackend(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return r.HandleRequest(ctx, "native-publication", host.ComponentDaemon, method, raw)
	})
	if _, err := client.SelectionAuthorize(ctx, selection); err != nil {
		t.Fatal(err)
	}
	original, err := client.Publish(ctx, publish)
	if err != nil {
		t.Fatal(err)
	}
	source := public.OutsideDecisionSourceFromWorker(publish.Authority.Worker.Source)
	request := public.OutsideDecisionPublicationReadParams{Version: 1, ExpectedProviderNamespace: f.namespace, Reader: public.OutsideDecisionHistoryReader{Source: source}, OutcomeID: publish.OutcomeID, RequestDigest: publish.RequestDigest}
	if _, err = client.PublicationRead(ctx, request); err == nil {
		t.Fatal("publication identifiers/live lease replaced independent reader authority")
	}
	history, err := client.PublicationRead(context.WithValue(t.Context(), nativeAuditProof{}, true), request)
	if err != nil || !history.Found || len(history.Receipts) != 1 || !reflect.DeepEqual(history.Receipts[0], original.Receipt) {
		t.Fatalf("independent historical read lost original receipt: %+v/%v", history, err)
	}
}
