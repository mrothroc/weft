package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	wire "wefthq.dev/weft/core/plugin/transport"
)

type gateSendSpy struct {
	Transport
	ordinary int
}

func (s *gateSendSpy) Send(_ context.Context, _ *Request) (*Response, error) {
	s.ordinary++
	return &Response{}, nil
}

func (s *gateSendSpy) sendDelegatedGate(context.Context, *Request, wire.GateCredentialReader, func() error) (*Response, error) {
	return nil, errors.New("unexpected delegated send")
}

func TestDeclaredGateWithoutPoolUsesOrdinarySend(t *testing.T) {
	target := &gateSendSpy{}
	req := &Request{Method: "evaluate", Params: json.RawMessage(`{"gate_name":"declared"}`)}
	decl := map[string][]string{"evaluate": {"declared"}}
	if _, err := sendRoutedInvocation(t.Context(), "fixture", req, &gateInvocation{name: "declared"}, target, decl, func() error { return nil }); err != nil || target.ordinary != 1 {
		t.Fatalf("non-pool declared gate did not send the ordinary frame: sends=%d error=%v", target.ordinary, err)
	}
	if _, err := sendRoutedInvocation(t.Context(), "fixture", req, nil, target, decl, func() error { return nil }); err == nil || target.ordinary != 1 {
		t.Fatalf("raw declared call reached the transport: sends=%d error=%v", target.ordinary, err)
	}
}

func TestPoolGateMissingReaderNeverSendsOrdinaryFrame(t *testing.T) {
	target := &gateSendSpy{}
	ctx := wire.WithRequiredGateCredential(t.Context())
	req := &Request{Method: "evaluate", Params: json.RawMessage(`{"gate_name":"declared","placement":"adhoc"}`)}
	decl := map[string][]string{"evaluate": {"declared"}}
	_, err := sendRoutedInvocation(ctx, "fixture", req, &gateInvocation{name: "declared"}, target, decl, func() error { return nil })
	var refusal *ProtocolError
	if target.ordinary != 0 || !errors.As(err, &refusal) || refusal.Code != "UNAUTHORIZED" || refusal.ErrorKind() != "worker_session_unavailable" {
		t.Fatalf("pool gate without reader crossed the send boundary: sends=%d error=%v", target.ordinary, err)
	}
}
