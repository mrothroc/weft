package adhocpolicy

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

func TestDriverKeepsExactReceipt(t *testing.T) {
	i := conformancetest.NewAdhocIssuer(t)
	scope := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: t.TempDir()}
	calls := 0
	p := New(scope, func(context.Context, daemonproto.AdhocEffectParams) (string, error) { calls++; return "reserved", nil })
	request := i.Sign(t, i.Operation(scope.Task("task", "lifetime", "1"), "reserve", "operation"))
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{daemonproto.MethodTaskAdhocReserve, daemonproto.MethodTaskAdhocInspect, daemonproto.MethodTaskAdhocReserve} {
		if _, err = p.Call(t.Context(), method, raw); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Fatal("driver replayed policy effect")
	}
}

func TestDriverPolicyRefusalRetainsReceipt(t *testing.T) {
	issuer := conformancetest.NewAdhocIssuer(t)
	scope := daemonproto.AdhocAttachmentScope{Audience: "provider", ProviderNamespace: "namespace", StoreID: "store", ProviderPartition: "partition", SourceRoot: t.TempDir()}
	calls := 0
	provider := New(scope, func(context.Context, daemonproto.AdhocEffectParams) (string, error) {
		calls++
		return "", errors.New("policy refused release")
	})
	request := issuer.Sign(t, issuer.Operation(scope.Task("task", "lifetime", "1"), "release", "operation"))
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	for n, method := range []string{daemonproto.MethodTaskAdhocRelease, daemonproto.MethodTaskAdhocInspect} {
		response, err := provider.Call(t.Context(), method, raw)
		if err != nil {
			t.Fatalf("policy refusal became a transport error: %v", err)
		}
		result, err := daemonproto.DecodeAdhocEffectResult(response, request)
		if err != nil || result.Receipt.Phase != "refused" || result.Receipt.Refusal != "policy refused release" || result.Historical != (n == 1) {
			t.Fatalf("policy refusal not retained exactly: %+v %v", result, err)
		}
	}
	if calls != 1 {
		t.Fatalf("policy refusal replayed effect: %d", calls)
	}
}
