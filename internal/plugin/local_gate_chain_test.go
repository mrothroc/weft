package plugin

import (
	"context"
	"errors"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
)

func TestChainLocalGateFuncs_FirstHandlerWins(t *testing.T) {
	calls := 0
	first := process.LocalGateFunc(func(_ context.Context, name string, _ any) (*coreresult.Result, bool, error) {
		calls++
		if name == "alpha" {
			return &coreresult.Result{GateName: "alpha", Passed: true}, true, nil
		}
		return nil, false, nil
	})
	second := process.LocalGateFunc(func(_ context.Context, name string, _ any) (*coreresult.Result, bool, error) {
		calls++
		if name == "beta" {
			return &coreresult.Result{GateName: "beta", Passed: true}, true, nil
		}
		return nil, false, nil
	})

	chain := ChainLocalGateFuncs(first, second)

	res, handled, err := chain(context.Background(), "alpha", nil)
	if err != nil || !handled || res.GateName != "alpha" {
		t.Fatalf("alpha: got handled=%v res=%+v err=%v", handled, res, err)
	}

	res, handled, err = chain(context.Background(), "beta", nil)
	if err != nil || !handled || res.GateName != "beta" {
		t.Fatalf("beta: got handled=%v res=%+v err=%v", handled, res, err)
	}

	res, handled, err = chain(context.Background(), "unknown", nil)
	if err != nil {
		t.Fatalf("unknown: unexpected err %v", err)
	}
	if handled || res != nil {
		t.Fatalf("unknown: expected fall-through, got handled=%v res=%+v", handled, res)
	}
}

func TestChainLocalGateFuncs_PropagatesError(t *testing.T) {
	sentinel := errors.New("boom")
	fn := process.LocalGateFunc(func(_ context.Context, _ string, _ any) (*coreresult.Result, bool, error) {
		return nil, false, sentinel
	})
	chain := ChainLocalGateFuncs(fn)
	_, _, err := chain(context.Background(), "x", nil)
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel error, got %v", err)
	}
}

func TestChainLocalGateFuncs_NilEntriesIgnored(t *testing.T) {
	called := false
	fn := process.LocalGateFunc(func(_ context.Context, _ string, _ any) (*coreresult.Result, bool, error) {
		called = true
		return &coreresult.Result{}, true, nil
	})
	chain := ChainLocalGateFuncs(nil, fn, nil)
	if _, handled, _ := chain(context.Background(), "x", nil); !handled {
		t.Fatalf("expected handled=true after skipping nil entries")
	}
	if !called {
		t.Fatalf("expected non-nil func to be called")
	}
}
