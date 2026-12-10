package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
)

func outsideCanonical(t *testing.T, name string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "core", "plugin", "daemonproto", "conformancetest", "testdata", "outside_decision", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

type canonicalDecisionBackend struct {
	t       *testing.T
	invalid bool
	calls   int
}

func canonicalDecisionResult[T any](b *canonicalDecisionBackend, p any, name string) (out T, err error) {
	b.calls++
	raw := outsideCanonical(b.t, name+"_response")
	if b.invalid {
		return out, nil
	}
	result, err := public.DecodeOutsideDecisionResponse(p, raw)
	if err != nil {
		return out, err
	}
	return result.(T), nil
}
func (b *canonicalDecisionBackend) Contract(_ context.Context, p public.OutsideDecisionContractParams) (public.OutsideDecisionContractResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionContractResult](b, p, "contract")
}
func (b *canonicalDecisionBackend) Context(_ context.Context, p public.OutsideDecisionContextParams) (public.OutsideDecisionContextResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionContextResult](b, p, "context")
}
func (b *canonicalDecisionBackend) Inventory(_ context.Context, p public.OutsideDecisionInventoryParams) (public.OutsideDecisionInventoryResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionInventoryResult](b, p, "inventory")
}
func (b *canonicalDecisionBackend) Publish(_ context.Context, p public.OutsideDecisionPublishParams) (public.OutsideDecisionPublishResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionPublishResult](b, p, "publish")
}
func (b *canonicalDecisionBackend) PublicationRead(_ context.Context, p public.OutsideDecisionPublicationReadParams) (public.OutsideDecisionPublicationReadResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionPublicationReadResult](b, p, "publication_read")
}
func (b *canonicalDecisionBackend) SelectionAuthorize(_ context.Context, p public.OutsideDecisionSelectionAuthorizeParams) (public.OutsideDecisionSelectionAuthorizeResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionSelectionAuthorizeResult](b, p, "selection_authorize")
}
func (b *canonicalDecisionBackend) SelectionRead(_ context.Context, p public.OutsideDecisionSelectionReadParams) (public.OutsideDecisionSelectionReadResult, error) {
	return canonicalDecisionResult[public.OutsideDecisionSelectionReadResult](b, p, "selection_read")
}

func completeDecisionRegistry(t *testing.T, b public.OutsideDecisionBackend) *Registry {
	t.Helper()
	r := NewRegistry()
	for _, method := range append([]string{host.MethodEnqueue, public.MethodDispatchLifecycleContract}, public.DispatchLifecycleMethods()...) {
		r.Register(host.ComponentDaemon, method, func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil })
	}
	r.registerInactiveDecisionHandlers(func() (public.OutsideDecisionBackend, error) { return b, nil }, func() (public.DispatchSettlementBackend, error) { return nil, nil })
	return r
}
func TestNativeDecisionProtocolCanonicalRoundTrip(t *testing.T) {
	b := &canonicalDecisionBackend{t: t}
	r := completeDecisionRegistry(t, b)
	for _, entry := range []struct{ method, name string }{
		{public.MethodOutsideDecisionContract, "contract"},
		{public.MethodOutsideDecisionContext, "context"},
		{public.MethodOutsideDecisionInventory, "inventory"},
		{public.MethodOutsideDecisionPublish, "publish"},
		{public.MethodOutsideDecisionPublicationRead, "publication_read"},
		{public.MethodOutsideDecisionSelectionAuthorize, "selection_authorize"},
		{public.MethodOutsideDecisionSelectionRead, "selection_read"},
	} {
		request := outsideCanonical(t, entry.name+"_request")
		result, err := r.HandleRequest(t.Context(), "canonical", host.ComponentDaemon, entry.method, request)
		if err != nil {
			t.Fatalf("%s: %v", entry.method, err)
		}
		decoded, err := public.DecodeOutsideDecisionRequest(entry.method, request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = public.DecodeOutsideDecisionResponse(decoded, result); err != nil {
			t.Fatalf("%s: %v", entry.method, err)
		}
	}
	if b.calls != 7 {
		t.Fatalf("routed %d methods", b.calls)
	}
	for _, missing := range append(append(public.OutsideDecisionMethods(), public.DispatchSettlementMethods()...), host.MethodEnqueue) {
		original := r.handlers[key(host.ComponentDaemon, missing)]
		delete(r.handlers, key(host.ComponentDaemon, missing))
		calls := b.calls
		if _, err := r.HandleRequest(t.Context(), "partial", host.ComponentDaemon, public.MethodOutsideDecisionContract, outsideCanonical(t, "contract_request")); err == nil || b.calls != calls {
			t.Fatalf("partial registry advertised: missing=%s calls=%d", missing, b.calls)
		}
		r.Register(host.ComponentDaemon, missing, original)
	}
}
func TestNativeDecisionProtocolInvalidResponseBeforeReturn(t *testing.T) {
	b := &canonicalDecisionBackend{t: t, invalid: true}
	r := completeDecisionRegistry(t, b)
	if _, err := r.HandleRequest(t.Context(), "bad-response", host.ComponentDaemon, public.MethodOutsideDecisionContext, outsideCanonical(t, "context_request")); err == nil {
		t.Fatal("invalid backend response escaped shared decoder")
	}
}
