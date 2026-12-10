package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestNativeDecisionBindingLatchBeforeProvider(t *testing.T) {
	calls := 0
	refused := errors.New("owner restart required")
	deps, err := WithInactiveNativeDecisionOwner(dispatch.Deps{ProjectRoot: "/fixture"}, func(context.Context, string, json.RawMessage) (json.RawMessage, error) { calls++; return nil, nil }, func(string) error { return refused })
	if err != nil {
		t.Fatal(err)
	}
	if _, err = deps.DecisionContext.Contract(t.Context(), public.OutsideDecisionContractParams{Version: 1}); err == nil || calls != 0 {
		t.Fatal("decision owner crossed restart latch", err, calls)
	}
	if _, err = deps.DecisionSettlement(t.Context()); err == nil || calls != 0 {
		t.Fatal("settlement owner crossed restart latch", err, calls)
	}
	legacy := dispatch.Deps{}
	if legacy.DecisionContext != nil || legacy.DecisionSettlement != nil {
		t.Fatal("ordinary dependencies selected native ownership")
	}
}
