package executor

import (
	"context"
	"fmt"
	"time"
)

// DefaultReadinessProbeTimeout bounds one engine-auth probe. It is deliberately
// short: a probe is an optional advisory check before admission effects, and an
// unresponsive CLI must not delay dispatch.
const DefaultReadinessProbeTimeout = 5 * time.Second

// Readiness is the credential state an adapter can observe for its engine CLI.
type Readiness uint8

const (
	// ReadinessUnknown means no probe is implemented, the probe could not be
	// interpreted, or it timed out. Callers proceed; readiness is advisory.
	ReadinessUnknown Readiness = iota
	// ReadinessReady means the probe observed a usable provider credential.
	ReadinessReady
	// ReadinessUnavailable means the probe proved no usable credential.
	ReadinessUnavailable
)

// ReadinessProbe is an optional adapter capability. An implementation runs one
// bounded, local auth-status subcommand and reports its result. It MUST NOT
// start a model turn or contact a model endpoint: the probe is a credential
// status check, not an execution. Adapters that do not implement it report
// ReadinessUnknown and dispatch proceeds.
type ReadinessProbe interface {
	ProbeReadiness(ctx context.Context) (Readiness, error)
}

// EngineAuthUnavailable is the typed refusal reason for a pre-effect engine-auth
// probe that proved no usable credential. It is an operator configuration
// problem: a redispatch without a login repeats it.
const EngineAuthUnavailable = "ENGINE_AUTH_UNAVAILABLE"

// EngineAuthUnavailableError is returned before any admission effect when the
// selected engine's readiness probe reported ReadinessUnavailable. It carries a
// ReasonCode so the dispatch refusal diagnostic can name ENGINE_AUTH_UNAVAILABLE
// without matching prose.
type EngineAuthUnavailableError struct {
	Engine  string
	Adapter string
}

func (e *EngineAuthUnavailableError) Error() string {
	engine := e.Engine
	if engine == "" {
		engine = "the selected engine"
	}
	return fmt.Sprintf("%s: %s has no usable model-provider credential", EngineAuthUnavailable, engine)
}

func (e *EngineAuthUnavailableError) ReasonCode() string { return EngineAuthUnavailable }
