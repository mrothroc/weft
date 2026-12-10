package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

// Positive admission fixtures explicitly support the required provider contract.
func (*appCaptureEnqueuer) ValidateRunContract(context.Context) error       { return nil }
func (*appCaptureEnqueuer) ValidateLifecycleContract(context.Context) error { return nil }

type runContractProbe struct{ calls int }

func (*runContractProbe) SubmitTask(context.Context, mcp.EnqueueRequest) error { return nil }
func (p *runContractProbe) ValidateRunContract(context.Context) error          { p.calls++; return nil }
func (p *runContractProbe) ValidateLifecycleContract(context.Context) error    { p.calls++; return nil }

func TestGuardedLifecycleContractPreservesRestartLatch(t *testing.T) {
	p := new(runContractProbe)
	latch := errors.New("restart required")
	g := &guardedDaemonEnqueuer{enqueuer: p, check: func(string) error { return latch }}
	if err := g.ValidateLifecycleContract(t.Context()); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatal("lifecycle negotiation crossed restart latch")
	}
	latch = nil
	if err := g.ValidateLifecycleContract(t.Context()); err != nil || p.calls != 1 {
		t.Fatal("lifecycle negotiation was not forwarded")
	}
}
func TestGuardedDaemonRunContractPreservesRestartLatch(t *testing.T) {
	p := new(runContractProbe)
	latch := errors.New("restart required")
	guard := &guardedDaemonEnqueuer{enqueuer: p, check: func(string) error { return latch }}
	if err := guard.ValidateRunContract(t.Context()); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatalf("negotiation masked restart latch: error=%v calls=%d", err, p.calls)
	}
	latch = nil
	if err := guard.ValidateRunContract(t.Context()); err != nil || p.calls != 1 {
		t.Fatalf("negotiation not forwarded: error=%v calls=%d", err, p.calls)
	}
}

func TestGuardedDedupContractIsExplicitlyForwarded(t *testing.T) {
	typ := reflect.TypeOf(&guardedDaemonEnqueuer{})
	if _, ok := typ.MethodByName("SubmissionDedupContract"); !ok {
		t.Fatal("shipping guard hides dedup attestation")
	}
}

type dedupGuardProbe struct{ calls int }

func (*dedupGuardProbe) SubmitTask(context.Context, mcp.EnqueueRequest) error { return nil }
func (p *dedupGuardProbe) SubmissionDedupContract(context.Context) (dispatch.SubmissionDedupAttestation, error) {
	p.calls++
	return dispatch.SubmissionDedupAttestation{Contract: "same-key-same-digest-retained-v1", NamespaceID: "probe"}, nil
}
func TestBindingLatchPreventsDedupNegotiation(t *testing.T) {
	p := new(dedupGuardProbe)
	latch := errors.New("restart latch")
	g := &guardedDaemonEnqueuer{enqueuer: p, check: func(string) error { return latch }}
	if _, err := g.SubmissionDedupContract(t.Context()); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatalf("latch not first: %v calls=%d", err, p.calls)
	}
	latch = nil
	att, err := g.SubmissionDedupContract(t.Context())
	if err != nil || att.NamespaceID != "probe" || p.calls != 1 {
		t.Fatal(att, err, p.calls)
	}
}
