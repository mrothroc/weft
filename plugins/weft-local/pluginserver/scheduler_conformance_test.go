package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/executor"
)

func TestPublicSchedulerConformance(t *testing.T) {
	conformancetest.RunScheduler(t, schedulerProviderFixture)
}
func schedulerProviderFixture(t *testing.T) conformancetest.SchedulerFixture {
	t.Helper()
	f, observed := fencingObservedFixture(t)
	id := f.createTask(t, "scheduler conformance")
	r := NewRegistry()
	for method, handler := range map[string]MethodHandler{
		daemonproto.MethodSchedulerLifecycleContract: f.backend.handleLifecycleContract,
		daemonproto.MethodSchedulerLease:             f.backend.handleLease,
		daemonproto.MethodSchedulerLifecycleApply:    f.backend.handleLifecycleApply,
		daemonproto.MethodSchedulerLeaseLost:         f.backend.handleLeaseLost,
		daemonproto.MethodSchedulerNack:              f.backend.handleNack,
		daemonproto.MethodSchedulerExtend:            f.backend.handleExtend,
	} {
		r.Register(hostproto.ComponentDaemon, method, handler)
	}
	return conformancetest.SchedulerFixture{
		Invoke: func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
			out, err := r.HandleRequest(ctx, "scheduler-conformance", hostproto.ComponentDaemon, method, raw)
			if err == nil {
				return out, nil
			}
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) {
				return nil, err
			}
			wire, e := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: "scheduler-conformance", Error: pe})
			if e != nil {
				return nil, e
			}
			pe.CaptureResponseErrorWire(wire, "scheduler-conformance")
			safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
			pe.CopyValidatedErrorEvidence(safe, func(original []byte, id string) bool {
				var r transport.Response
				return jsonstrict.Decode(original, &r) == nil && r.RequestID == id
			})
			return nil, safe
		},
		Replace: func(ctx context.Context, a daemonproto.SchedulerAcquisition) (daemonproto.SchedulerWorkLease, error) {
			if _, err := f.backend.queue.UpdateAcquisition(ctx, a, daemonproto.MethodSchedulerNack, 0); err != nil {
				return daemonproto.SchedulerWorkLease{}, err
			}
			next, err := f.lease(t)
			return hostproto.SchedulerWorkLeaseToWire(next), err
		},
		Snapshot: func(context.Context) (json.RawMessage, error) { return fencingSnapshot(t, f, id), nil },
		FailNextLease: func(_ context.Context, phase conformancetest.SchedulerFailurePhase, barrier func(daemonproto.SchedulerAcquisition) error) error {
			original := f.backend.hydrator
			f.backend.hydrator = fencingHydrator(func(ctx context.Context, args map[string]any) (*executor.Quest, error) {
				f.backend.hydrator = original
				if err := barrier(fencingHeadAcquisition(t, f, id)); err != nil {
					return nil, err
				}
				if phase == conformancetest.SchedulerFailureHydrate {
					return nil, errors.New("injected hydration failure")
				}
				quest, err := original.Hydrate(ctx, args)
				if err != nil {
					return nil, err
				}
				if quest.Context.Extra == nil {
					quest.Context.Extra = map[string]any{}
				}
				quest.Context.Extra["encode_failure"] = func() {}
				return quest, nil
			})
			return nil
		},
		QueueEffects: func(context.Context) ([]conformancetest.SchedulerQueueEffect, error) {
			observed.mu.Lock()
			defer observed.mu.Unlock()
			out := make([]conformancetest.SchedulerQueueEffect, len(observed.updates))
			for i, effect := range observed.updates {
				out[i] = conformancetest.SchedulerQueueEffect{Operation: effect.operation, Acquisition: effect.acquisition}
			}
			return out, nil
		},
	}
}
