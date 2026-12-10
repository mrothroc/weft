package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

func TestLifecycleBridgeRefusesBeforeBackend(t *testing.T) {
	t.Parallel()
	r := NewRegistry()
	r.Register(hostproto.ComponentDaemon, hostproto.MethodEnqueue, func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil })
	calls := 0
	registerDispatchLifecycleHandlers(r, func() (daemonproto.DispatchLifecycleBackend, error) {
		calls++
		return nil, errors.New("private-backend-canary")
	})
	methods := append([]string{daemonproto.MethodDispatchLifecycleContract}, daemonproto.DispatchLifecycleMethods()...)
	for _, method := range methods {
		_, err := r.HandleRequest(t.Context(), "request", hostproto.ComponentDaemon, method, json.RawMessage(`{"version":1,"private-backend-canary":true}`))
		var pe *transport.ProtocolError
		if !errors.As(err, &pe) || pe.Code != daemonproto.CodeInvalidParams || calls != 0 {
			t.Fatal("malformed lifecycle request reached backend or lost typed strict refusal")
		}
	}
	_, err := r.HandleRequest(context.Background(), "request", hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleContract, json.RawMessage(`{"version":1}`))
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleRequired || calls != 1 {
		t.Fatal("unsupported storage advertised a working lifecycle contract")
	}
}

type lifecycleContractBackendFixture struct {
	daemonproto.DispatchLifecycleBackend
}

func (lifecycleContractBackendFixture) Contract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	provider := receiptprovider.New(receiptprovider.Hooks{})
	provider.Namespace = "namespace"
	return provider.Contract(ctx)
}
func TestLifecycleBridgeContractRequiresRegisteredRoster(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{daemonproto.MethodWorkSessionRelease, hostproto.MethodEnqueue} {
		r := NewRegistry()
		calls := 0
		r.Register(hostproto.ComponentDaemon, hostproto.MethodEnqueue, func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil })
		registerDispatchLifecycleHandlers(r, func() (daemonproto.DispatchLifecycleBackend, error) {
			calls++
			return lifecycleContractBackendFixture{}, nil
		})
		raw, e := r.HandleRequest(t.Context(), "request", hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleContract, json.RawMessage(`{"version":1}`))
		if e != nil {
			t.Fatal(e)
		}
		if _, e = daemonproto.DecodeDispatchLifecycleContractResult(raw); e != nil {
			t.Fatal(e)
		}
		r.mu.Lock()
		delete(r.handlers, key(hostproto.ComponentDaemon, missing))
		r.mu.Unlock()
		_, e = r.HandleRequest(t.Context(), "request", hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleContract, json.RawMessage(`{"version":1}`))
		var pe *transport.ProtocolError
		if !errors.As(e, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleRequired || calls != 1 {
			t.Fatal("partial method registry advertised a complete receipt contract")
		}
	}
}
