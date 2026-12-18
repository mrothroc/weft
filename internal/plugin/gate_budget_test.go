package plugin

import (
	"context"
	"os"
	"testing"
	"time"
)

func bundledGateManifest(t *testing.T) *Manifest {
	t.Helper()
	data, err := os.ReadFile("bundled/staged/weft-local/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func budgetRouter(m *Manifest, tr Transport) *ComponentRouter {
	pm := NewPluginManager()
	pm.plugins[m.Name] = &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: m, Source: SourceProject}, Transport: tr, State: StateActive, ActiveComps: map[string]bool{"gates": true}}
	return NewComponentRouter(pm)
}

func TestGateRequestLimitCoversDeclaredVerificationLimits(t *testing.T) {
	m := bundledGateManifest(t)
	rt, release := gatedBackstopTransport(t, RecoveryRequestTimeout(m))
	clock := &backstopClock{}
	rt.timeoutContext = clock.withTimeout
	router := budgetRouter(m, rt)
	received := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = WithProgress(ctx, func(s string) {
		if s == "received" {
			close(received)
		}
	})
	done := make(chan backstopResult, 1)
	go func() {
		req := slowSendRequest()
		req.Params = []byte(`{"gate_name":"verification","evidence_json":"{}"}`)
		reply, err := router.routeGate(ctx, "verification", req, nil)
		done <- backstopResult{reply, err}
	}()
	awaitBackstopSignal(t, received)
	const testLimit = 15 * time.Minute
	const build = 5 * time.Minute
	const base = 2*build + testLimit                    // materialize, rerun, go list
	const required = build + testLimit + base + 4*build // selection, policy before/after, overhead
	const outer = 77 * time.Minute
	if clock.timeout < required || clock.timeout != outer {
		t.Errorf("armed %v, need at least %v for verification, want %v with reserves", clock.timeout, required, outer)
	} else {
		clock.advance(t, required, outer)
	}
	release()
	if got := awaitBackstopResult(t, done); got.err != nil || got.response == nil {
		t.Fatalf("response: %+v", got)
	}
}
