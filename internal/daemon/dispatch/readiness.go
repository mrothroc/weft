package dispatch

import (
	"context"
	"log/slog"
	"time"

	iexecutor "wefthq.dev/weft/internal/executor"
)

// readinessProbeTimeout resolves the bounded engine-auth preflight budget.
func (s *Service) readinessProbeTimeout() time.Duration {
	if s.deps.ReadinessProbeTimeout > 0 {
		return s.deps.ReadinessProbeTimeout
	}
	return iexecutor.DefaultReadinessProbeTimeout
}

// probeEngineReadiness runs an optional, bounded, pre-effect readiness probe for
// the selected engine. It never executes the engine and never contacts a model:
// an adapter without a probe, or one reporting Unknown or an error, proceeds.
// Only a proven unavailable credential refuses, before any admission effect.
func (s *Service) probeEngineReadiness(ctx context.Context, engine string) error {
	if s.deps.Registry == nil || engine == "" {
		return nil
	}
	instance, err := s.deps.Registry.Get(engine)
	if err != nil {
		slog.WarnContext(ctx, "engine readiness probe lookup failed; proceeding", "engine", engine, "error", err)
		return nil
	}
	probe, ok := instance.(iexecutor.ReadinessProbe)
	if !ok {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, s.readinessProbeTimeout())
	defer cancel()
	state, err := probe.ProbeReadiness(probeCtx)
	if err != nil {
		slog.WarnContext(ctx, "engine readiness probe failed; proceeding", "engine", engine, "error", err)
		return nil
	}
	if state == iexecutor.ReadinessUnavailable {
		return &iexecutor.EngineAuthUnavailableError{Engine: engine}
	}
	return nil
}
