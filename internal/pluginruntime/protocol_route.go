package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"wefthq.dev/weft/internal/plugin"
)

// routedFault wraps a *plugin.ProtocolError raised while routing a component
// request. Its Error() text is byte-identical to the message routeComponent
// has always produced, but it implements Unwrap so errors.As recovers the
// original protocol error — including Details, which carries error_kind.
//
// WHY: the daemon protocol returns NOT_FOUND for a missing task as well as a
// missing method. Only the Details["error_kind"] distinguishes them, so a
// routing layer that keeps the code in text and drops Details makes the two
// indistinguishable to every caller (ADR 0015).
//
// The type name deliberately does NOT end in "ProtocolError": it is not a
// wire shape, and that suffix is reserved for the canonical envelope by
// tools/lint-wire-payload-shape.
type routedFault struct {
	component string
	method    string
	cause     *plugin.ProtocolError
}

func (e *routedFault) Error() string {
	return fmt.Sprintf("%s plugin %s failed [%s]: %s", e.component, e.method, e.cause.Code, e.cause.Message)
}

func (e *routedFault) Unwrap() error { return e.cause }

func routeDaemon(ctx context.Context, router *plugin.ComponentRouter, method string, params any, out any) error {
	return routeComponent(ctx, router, "daemon", method, params, out)
}

func routeComponent(ctx context.Context, router *plugin.ComponentRouter, component, method string, params any, out any) error {
	if router == nil {
		return fmt.Errorf("%s plugin %s unavailable: component router is nil", component, method)
	}
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode %s plugin %s params: %w", component, method, err)
	}

	req := &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: component,
		Method:    method,
		Params:    rawParams,
		RequestID: uuid.NewString(),
	}

	var resp *plugin.Response
	switch component {
	case "daemon":
		resp, err = router.RouteDaemon(ctx, req)
	default:
		err = fmt.Errorf("unsupported pluginruntime component %q", component)
	}
	if err != nil {
		var protocolErr *plugin.ProtocolError
		if errors.As(err, &protocolErr) {
			return &routedFault{component: component, method: method, cause: protocolErr}
		}
		return err
	}
	if resp == nil {
		return fmt.Errorf("%s plugin %s returned nil response", component, method)
	}
	if resp.Error != nil {
		return &routedFault{component: component, method: method, cause: resp.Error}
	}
	if out == nil || len(resp.Result) == 0 || string(resp.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("decode %s plugin %s response: %w", component, method, err)
	}
	return nil
}
