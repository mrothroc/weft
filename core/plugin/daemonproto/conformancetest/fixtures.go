// Package conformancetest supplies provider-neutral daemon wire conformance cases.
// Providers opt into each capability suite; a selected suite never silently skips.
package conformancetest

import (
	"context"
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

type Scenario string

const (
	ScenarioEnqueue    Scenario = "enqueue"
	ScenarioRedispatch Scenario = "redispatch"
)

type Factory func(t *testing.T, scenario Scenario) Fixture

type Acceptance struct {
	Binding                   daemonproto.DispatchLifecycleBinding
	Handle                    daemonproto.DispatchLifecycleHandle
	OwnershipToken            string
	ExpectedProviderNamespace string
	EffectID                  string
	Request                   json.RawMessage
	RequestDigest             string
}
type Fixture struct {
	// OutsideDecisionContext opts into coherent context acquisition before reservation.
	OutsideDecisionContext         bool
	TaskID, EscalationID, RepoRoot string
	// Actor is the provider-permitted opaque identity used for reopen/restore.
	Actor                  string
	Invoke                 func(context.Context, string, json.RawMessage) (json.RawMessage, error)
	BuildAcceptanceRequest func(context.Context, daemonproto.DispatchLifecycleBinding) (json.RawMessage, error)
	Accept                 func(context.Context, Acceptance) (daemonproto.DispatchLifecycleReceipt, error)
	AcceptedCount          func(context.Context) (int, error)
}
