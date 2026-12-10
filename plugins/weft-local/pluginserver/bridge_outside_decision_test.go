package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

type inactiveDecisionRegistrar interface {
	registerInactiveDecisionHandlers(func() (public.OutsideDecisionBackend, error), func() (public.DispatchSettlementBackend, error))
}

func TestNativeDecisionProtocolCompleteBackendRequired(t *testing.T) {
	registry := NewRegistry()
	registrar, ok := any(registry).(inactiveDecisionRegistrar)
	if !ok {
		t.Fatal("explicit inactive decision dispatcher missing")
	}
	calls := 0
	registrar.registerInactiveDecisionHandlers(func() (public.OutsideDecisionBackend, error) { calls++; return nil, errors.New("private-backend") }, func() (public.DispatchSettlementBackend, error) { calls++; return nil, errors.New("private-backend") })
	for _, method := range append(public.OutsideDecisionMethods(), append([]string{public.MethodDispatchSettlementContract}, public.DispatchSettlementMethods()...)...) {
		_, err := registry.HandleRequest(t.Context(), "request", host.ComponentDaemon, method, json.RawMessage(`{"version":1,"unknown":true}`))
		var refusal *transport.ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != public.CodeInvalidParams || calls != 0 {
			t.Fatalf("%s malformed request reached backend: calls=%d err=%v", method, calls, err)
		}
	}
	for _, method := range []string{public.MethodOutsideDecisionContract, public.MethodDispatchSettlementContract} {
		_, err := registry.HandleRequest(t.Context(), "request", host.ComponentDaemon, method, json.RawMessage(`{"version":1}`))
		if err == nil || calls != 0 {
			t.Fatalf("%s incomplete callable profile advertised: %v", method, err)
		}
	}
}

func TestNativeDecisionProfileRefusesIncompleteComposition(t *testing.T) {
	r := NewRegistry()
	if err := RegisterInactiveNativeDecisionProfile(r, nil, nil); err == nil {
		t.Fatal("missing owner profile accepted")
	}
	for _, method := range public.OutsideDecisionMethods() {
		if r.hasMethods(host.ComponentDaemon, []string{method}) {
			t.Fatalf("invalid profile installed %s", method)
		}
	}
}
