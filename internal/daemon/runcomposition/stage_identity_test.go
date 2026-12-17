package runcomposition

import (
	"context"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

func TestFreshHeadObservation(t *testing.T) {
	r := NewStageHeadResolver(nil, func(context.Context) error { return nil })
	c := executor.RunStateContext{Run: executor.RunBinding{RunID: "run"}}
	id := worker.StageIdentity{Principal: "second", PortabilityScope: "scope"}
	r.heads[id.Principal] = issuedHead{context: c, stage: "inspect", visit: 2, identity: id}
	if err := r.ObserveFreshInvocation(t.Context(), c, "inspect", 2, id); err != nil {
		t.Fatal(err)
	}
	if r.ObserveFreshInvocation(t.Context(), c, "inspect", 3, id) == nil {
		t.Fatal("stale visit")
	}
	if r.ObserveStageInvocation(t.Context(), c, "inspect", 2, executor.AffinitySession{Principal: id.Principal, PortabilityScope: id.PortabilityScope}) == nil {
		t.Fatal("missing native identity")
	}
	id.PortabilityScope = "other"
	if r.ObserveFreshInvocation(t.Context(), c, "inspect", 2, id) == nil {
		t.Fatal("changed scope")
	}
}
