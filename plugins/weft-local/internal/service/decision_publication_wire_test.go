package service_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"context"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/internal/mcp"
	local "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestNativeDecisionSignedAdhocWire(t *testing.T) {
	issuer := conformancetest.NewAdhocIssuer(t)
	fixture, owner := nativeAdhocFixture(t, issuer)
	native := owner.Store.(*sqlite.SQLiteStore).DecisionContextStore()
	contract, err := native.DispatchAcceptanceContract(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	owner.Store = native
	owner.Attachment.ProviderNamespace = contract.ProviderNamespace
	var scope public.AdhocEffectScope
	if err = native.WithTx(t.Context(), func(tx storage.Store) error {
		var e error
		scope, e = sqlite.AdhocTaskScope(t.Context(), tx, owner.Attachment, fixture.Scope.TaskRef)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"reserve", "activate"} {
		result, e := owner.Apply(t.Context(), issuer.Sign(t, issuer.Operation(scope, kind, kind)))
		if e != nil || result.Receipt.Phase == "refused" {
			t.Fatal(kind, result, e)
		}
	}
	event := executor.EscalationEvent{TaskID: scope.TaskRef, Reason: executor.EscalationReasonHumanReviewRequest, Question: "Proceed?", Options: []string{"yes"}, Metadata: map[string]string{"outside_decision_outcome_id": "outcome", "outside_decision_selected_event_id": "selected"}}
	operation := issuer.Operation(scope, "escalate", "publish")
	operation.Command, err = json.Marshal(public.TaskAdhocCommand{Message: event.Reason, Event: &event})
	if err != nil {
		t.Fatal(err)
	}
	source := public.OutsideDecisionAdhocSource{Kind: "adhoc", ProviderNamespace: contract.ProviderNamespace, EntityRef: scope.TaskRef, RunID: operation.Run.RunID, Attempt: operation.Run.Attempt, ExecutionID: operation.ExecutionID, LeaseGeneration: operation.LeaseGeneration, LeaseReferenceDigest: operation.LeaseFingerprint}
	p := public.OutsideDecisionPublishParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, Authority: public.OutsideDecisionAuthority{Kind: "adhoc", Adhoc: &public.OutsideDecisionAdhocAuthority{Source: source, Effect: issuer.Sign(t, operation)}}, OutcomeID: "outcome", SelectedEventID: "selected"}
	p.Payload, err = json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	p.RequestDigest, err = public.OutsideDecisionPublicationDigest(public.OutsideDecisionSourceFromAdhoc(source), p.OutcomeID, p.SelectedEventID, p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := local.New("", local.WithProjectRoot(owner.Root), local.WithNativeDecisionStore(native))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := plugin.Close(); err != nil {
			t.Error(err)
		}
	})
	backend := &service.DecisionPublicationBackend{Store: native, Worker: sqlite.NewSQLiteTaskLeaserWithProjectRoot(native.DB(), "unused-worker", owner.Root, nil), Adhoc: owner, Tasks: owner.TaskService, History: &publicationHistory{}}
	registry := pluginserver.NewRegistry()
	if err = pluginserver.RegisterInactiveNativeDecisionProfile(registry, plugin, backend); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewProtocolDecisionBackend(func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		return registry.HandleRequest(ctx, "signed-publication", "daemon", method, raw)
	})
	bad := p
	arm := *p.Authority.Adhoc
	arm.Effect.Reference.Signature = "forged"
	bad.Authority.Adhoc = &arm
	if _, err = client.Publish(t.Context(), bad); err == nil {
		t.Fatal("forged signed authority crossed wire")
	}
	original, err := client.Publish(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	again, err := client.Publish(t.Context(), p)
	if err != nil || !reflect.DeepEqual(original, again) {
		t.Fatal("signed publication replay", err)
	}
}
