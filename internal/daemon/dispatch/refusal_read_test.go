package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestNamedPlacementRefusalRead(t *testing.T) {
	s, rpc, _, input := namedPlacementFixture(t)
	s.deps.AdmissionScope = "fixture"
	rpc.enqueueErr = errors.New("unclassified refusal")
	_, r, err := submitNamedFixture(t, s, input)
	if err == nil {
		t.Fatal("expected unknown")
	}
	env, _, err := daemonproto.DecodePlacementEnqueueParams(rpc.envelopes[0], rpc.contract)
	if err != nil {
		t.Fatal(err)
	}
	placements := s.deps.Placements.(*fakeNamedPlacements)
	provider := placements.providers[input.Placement]
	provider.ValidateBindings = func(string) error { return nil }
	reads := 0
	provider.Call = func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		reads++
		p, e := daemonproto.DecodeDispatchRefusalReadParams(raw)
		if e != nil || method != daemonproto.MethodDispatchRefusalRead || p.ProviderAdmissionKey != r.ProviderAdmissionKey || p.RunID != r.Run.RunID || p.Namespace != rpc.contract.DedupNamespaceID || p.RequestDigest != env.RequestDigest {
			t.Fatal("wrong query", e)
		}
		return json.Marshal(daemonproto.DispatchRefusalReadResult{Identity: p, Decision: "refused", DecisionDigest: strings.Repeat("a", 64), Session: "inactive", Lease: "inactive", FinalForOccurrence: true})
	}
	placements.providers[input.Placement] = provider
	read := func(ctx context.Context, record admissionstore.Record, p daemonproto.DispatchRefusalReadParams) (json.RawMessage, func() error, error) {
		return ReadDispatchRefusal(ctx, record, p, s.deps.ProjectRoot, "fixture", placements, nil, nil)
	}
	sel := admissionstore.RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
	v, err := s.journal().SettleRefused(t.Context(), sel, "operator", "incident", read)
	if err != nil || reads != 1 || !v.Submission.Sealed || v.Submission.Request != nil || v.Record.FrozenRequest != nil {
		t.Fatal(err, reads)
	}
	if _, _, err = submitNamedFixture(t, s, input); !errors.Is(err, admissionstore.ErrRejected) || reads != 1 || len(rpc.envelopes) != 1 {
		t.Fatal("replayed sealed occurrence", err)
	}
}
