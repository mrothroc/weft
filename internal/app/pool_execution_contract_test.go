package app

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

type poolExecutionProbe struct{ calls int }

func (*poolExecutionProbe) SubmitTask(context.Context, dispatch.EnqueueRequest) error { return nil }
func (p *poolExecutionProbe) ValidateExecutionContract(context.Context, dispatch.EnqueueRequest) error {
	p.calls++
	return nil
}

func TestGuardedPoolExecutionCapabilityPreservesRestartLatch(t *testing.T) {
	p := new(poolExecutionProbe)
	latch := errors.New("owner restart required")
	g := &guardedDaemonEnqueuer{enqueuer: p, check: func(string) error { return latch }}
	req := dispatch.EnqueueRequest{Contract: daemonproto.EnqueueContract{ExecutionSettingsVersion: 1}}
	if err := dispatch.ValidatePoolExecution(t.Context(), g, req); !errors.Is(err, latch) || p.calls != 0 {
		t.Fatalf("execution guard did not preserve restart latch: %v calls=%d", err, p.calls)
	}
	latch = nil
	if err := dispatch.ValidatePoolExecution(t.Context(), g, req); err != nil || p.calls != 1 {
		t.Fatalf("execution contract not forwarded: %v calls=%d", err, p.calls)
	}
}
