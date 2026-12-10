//go:build unix

package dispatch_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestAdhocLeaseTimingDefaults(t *testing.T) {
	timing, err := dispatch.ResolveAdhocLeaseTiming(nil)
	if err != nil {
		t.Fatal(err)
	}
	if timing.TTL != 30*time.Second || timing.RenewalCadence != 10*time.Second {
		t.Fatalf("defaults = %+v, want TTL 30s and cadence 10s", timing)
	}
}

func TestAdhocLeaseTimingInvalid(t *testing.T) {
	for _, tc := range []struct {
		name         string
		ttl, cadence time.Duration
		message      string
	}{
		{"zero-ttl", 0, time.Second, "TTL must be positive"},
		{"negative-ttl", -time.Second, time.Second, "TTL must be positive"},
		{"zero-cadence", time.Second, 0, "cadence must be positive"},
		{"negative-cadence", time.Second, -time.Second, "cadence must be positive"},
		{"equal", time.Second, time.Second, "cadence must be less than TTL"},
		{"greater", time.Second, 2 * time.Second, "cadence must be less than TTL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, engine, _, a, deps := adhocFixture(t, false)
			a.LeaseTiming = &dispatch.AdhocLeaseTiming{TTL: tc.ttl, RenewalCadence: tc.cadence}
			if _, err := dispatch.ResolveAdhocLeaseTiming(a.LeaseTiming); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("resolver error = %v, want %q", err, tc.message)
			}
			if _, err := dispatch.NewService(deps).Dispatch(t.Context(), adhocInput()); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("dispatch error = %v, want %q", err, tc.message)
			}
			if len(engine.roots) != 0 {
				t.Fatal("invalid timing started engine")
			}
		})
	}
}

type renewalStageEngine struct {
	base     executor.RuntimeEngine
	renewals chan struct{}
	observed int
}

func (e *renewalStageEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if lease.LeaseTimeout != 3*time.Second {
		return gate.StageOutput{}, fmt.Errorf("lease TTL = %s, want 3s", lease.LeaseTimeout)
	}
	// Discard bootstrap/provisioning observations; count only renewals in this stage.
	for len(e.renewals) > 0 {
		<-e.renewals
	}
	for e.observed < 2 {
		select {
		case <-e.renewals:
			e.observed++
		case <-ctx.Done():
			return gate.StageOutput{}, ctx.Err()
		}
	}
	return e.base.Execute(ctx, lease, ws)
}

type renewalStageSink struct {
	executor.EventSink
	renewals chan struct{}
}

func (s renewalStageSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	receipt, err := s.EventSink.Deliver(ctx, event)
	if err == nil && receipt.Accepted && event.Kind == "renewal_observation" {
		select {
		case s.renewals <- struct{}{}:
		default:
		}
	}
	return receipt, err
}

func TestAdhocLeaseTimingShortRenewal(t *testing.T) {
	_, base, _, a, deps := adhocFixture(t, false)
	timing, err := dispatch.ResolveAdhocLeaseTiming(&dispatch.AdhocLeaseTiming{TTL: 3 * time.Second, RenewalCadence: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	a.LeaseTiming = &timing
	engine := &renewalStageEngine{base: base, renewals: make(chan struct{}, 16)}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return engine, nil }
	a.WrapSink = func(s executor.EventSink) executor.EventSink { return renewalStageSink{s, engine.renewals} }
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	out, err := dispatch.NewService(deps).Dispatch(ctx, adhocInput())
	if err != nil {
		t.Fatal(err)
	}
	if engine.observed < 2 || len(base.roots) != 1 || out.Observation == nil || !out.Observation.Terminal.Confirmed {
		t.Fatalf("stage renewal not proven: observed=%d stages=%d outcome=%+v", engine.observed, len(base.roots), out)
	}
	t.Logf("observed %d renewals during one stage", engine.observed)
}
