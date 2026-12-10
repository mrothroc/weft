package conformancetest

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// SchedulerFactory creates a fresh provider with one eligible generic item.
type SchedulerFactory func(t *testing.T) SchedulerFixture

// SchedulerFailurePhase identifies a preparation failure before a lease reply.
type SchedulerFailurePhase string

const (
	SchedulerFailureHydrate SchedulerFailurePhase = "hydrate"
	SchedulerFailureEncode  SchedulerFailurePhase = "encode"
)

// SchedulerQueueEffect records an attempted acquisition-bound queue operation.
type SchedulerQueueEffect struct {
	Operation   string
	Acquisition daemonproto.SchedulerAcquisition
}

// SchedulerFixture exposes provider-neutral test controls, never production hooks.
// Invoke preserves validated original error evidence. Replace uses independent
// control access so it cannot deadlock behind the blocked lease request.
// Snapshot covers state, ownership, sessions and effect evidence deterministically.
// FailNextLease invokes its callback after capture and before the injected failure.
type SchedulerFixture struct {
	Invoke        func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Replace       func(context.Context, daemonproto.SchedulerAcquisition) (daemonproto.SchedulerWorkLease, error)
	Snapshot      func(context.Context) (json.RawMessage, error)
	FailNextLease func(context.Context, SchedulerFailurePhase, func(daemonproto.SchedulerAcquisition) error) error
	QueueEffects  func(context.Context) ([]SchedulerQueueEffect, error)
}
