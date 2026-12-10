package mcp

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/internal/plugin"
)

// questFireTimeout bounds a single fire-and-forget mirror dispatch.
const questFireTimeout = 15 * time.Second

// questActivitySinkCapability is the capability contract a component must
// advertise to receive mirrored quest activity events. The firer discovers the
// fire target by this capability rather than by a hardcoded component/plugin
// name, so the interactive quest component (which does NOT advertise it) is
// never mis-selected as the sink.
const questActivitySinkCapability = "quest:activity-sink"

// questFireConcurrency caps the number of in-flight mirror dispatch goroutines.
// Quest actions are human-paced, so a small bound is ample; excess fires are
// dropped (best-effort mirroring) rather than allowed to pile up unbounded.
const questFireConcurrency = 8

// questRouter is the minimal ComponentRouter surface the firer needs. It is an
// interface so the firer is unit-testable with a fake. *plugin.ComponentRouter
// satisfies it.
type questRouter interface {
	// ComponentForCapability resolves the component advertising the given
	// capability, or ("", false) when none is active.
	ComponentForCapability(capability string) (string, bool)
	RouteComponent(ctx context.Context, component string, req *plugin.Request) (*plugin.Response, error)
}

// RouterQuestFirer delivers QuestEvents to whatever component advertises the
// quest:activity-sink capability, via the ComponentRouter's generic
// RouteComponent. Delivery is fire-and-forget: Fire returns immediately and
// dispatches on a background goroutine with its own bounded context, so a slow
// or failing sink never blocks or alters the user-visible quest tool result.
//
// The firer resolves the sink by capability at fire-time (not construction) so
// it stays correct across ownership flips and never propagates an error to the
// caller. When NO component advertises quest:activity-sink, Fire no-ops
// gracefully; when the resolved sink returns an error, it is logged and dropped
// — mirroring is best-effort and must never block the agent Stop hook.
type RouterQuestFirer struct {
	router questRouter
	// sem bounds concurrent dispatch goroutines; a non-blocking acquire drops
	// the fire when the bound is reached.
	sem chan struct{}
}

// NewRouterQuestFirer constructs a firer over the given router. A nil router
// (including a typed-nil interface value) makes Fire a no-op.
func NewRouterQuestFirer(router questRouter) *RouterQuestFirer {
	return &RouterQuestFirer{
		router: router,
		sem:    make(chan struct{}, questFireConcurrency),
	}
}

// Fire enqueues an event for asynchronous delivery and returns immediately.
func (f *RouterQuestFirer) Fire(event QuestEvent) {
	if f == nil || isNilRouter(f.router) {
		return
	}
	component, ok := f.router.ComponentForCapability(questActivitySinkCapability)
	if !ok {
		// No component advertises quest:activity-sink — nothing to mirror to.
		// Fire-and-forget: no-op gracefully, never block or error the caller.
		return
	}
	if event.Timestamp == "" {
		// timefmt-format-allow: quest event wire payload; the quest store stamps its own created_at via timefmt.Format and this value only rides in payload_json (a JSON blob), never a lexically ordered column
		event.Timestamp = time.Now().UTC().Format(time.RFC3339)
	}

	// Non-blocking acquire: bound concurrent dispatches and drop on saturation
	// rather than blocking the caller or growing goroutines unboundedly.
	select {
	case f.sem <- struct{}{}:
	default:
		slog.Info("quest mirror dispatch dropped: concurrency bound reached",
			"action", event.Action, "strand_id", event.StrandID)
		return
	}

	router := f.router
	go func() {
		defer func() { <-f.sem }()
		if err := dispatchQuestEvent(router, component, event); err != nil {
			slog.Warn("quest mirror dispatch failed",
				"action", event.Action,
				"strand_id", event.StrandID,
				"component", component,
				"error", err,
			)
		}
	}()
}

// dispatchQuestEvent performs one synchronous fire to the resolved activity
// sink component. It uses a fresh background context (the originating request
// context is already cancelled by the time the goroutine runs) with a bounded
// timeout.
func dispatchQuestEvent(router questRouter, component string, event QuestEvent) error {
	params, err := json.Marshal(event)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), questFireTimeout)
	defer cancel()

	req := &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: component,
		Method:    "fire",
		Params:    params,
		RequestID: uuid.NewString(),
	}

	resp, err := router.RouteComponent(ctx, component, req)
	if err != nil {
		return err
	}
	if resp != nil && resp.Error != nil {
		return plugin.WithProtocolErrorText(resp.Error, "quest fire sink error: "+resp.Error.Message)
	}
	return nil
}

// isNilRouter reports whether the router is nil, including a typed-nil value
// (e.g. a (*plugin.ComponentRouter)(nil) or any other implementation) passed
// through the interface. Reflection covers every pointer/map/chan/func/slice
// implementation, not just the concrete ComponentRouter.
func isNilRouter(r questRouter) bool {
	if r == nil {
		return true
	}
	v := reflect.ValueOf(r)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.Func, reflect.Slice, reflect.Interface:
		return v.IsNil()
	default:
		return false
	}
}
