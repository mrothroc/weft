package adhoclease_test

import (
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

func TestRunStateActiveGrantRecheck(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	if err := f.store.RecheckActiveGrant(t.Context(), g, nil); err != nil {
		t.Fatal(err)
	}
	other := g
	other.OwnerID = "foreign"
	if err := f.store.RecheckActiveGrant(t.Context(), other, nil); err == nil {
		t.Fatal("wrong owner")
	}
	f.clock.Add(int64(2 * time.Second))
	if err := f.store.RecheckActiveGrant(t.Context(), g, nil); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal(err)
	}
}
