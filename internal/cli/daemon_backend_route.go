package cli

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"wefthq.dev/weft/internal/plugin"
)

// routeDaemonBackend is the shared host→plugin round-trip for the neutral
// worker-side daemon backends that route over the DaemonRouter SEAM (retry
// policy, prompt context). It differs from routeDaemonMethod (daemon_plugin_route.go)
// only in that it takes the DaemonRouter interface — so the parity tests can
// drive the REAL plugin handlers through an in-process registry fake — and
// returns transport/plugin errors verbatim for the caller to degrade on, rather
// than applying a mapErr callback.
//
// idPrefix namespaces the synthesized RequestID per backend (e.g. "retry",
// "prompt") for log correlation. A nil response, transport error, or plugin
// error is returned to the caller; a null/empty result with a non-nil out is a
// no-op (out left unchanged).
func routeDaemonBackend(router DaemonRouter, idPrefix, method string, params any, out any) error {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encode daemon %s params for %s: %w", idPrefix, method, err)
	}
	resp, err := router.RouteDaemon(context.Background(), &plugin.Request{
		Type:      plugin.TypeRequest,
		Method:    method,
		Params:    rawParams,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		return err
	}
	if resp == nil {
		return fmt.Errorf("daemon plugin %s returned nil response", method)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out == nil || len(resp.Result) == 0 || string(resp.Result) == "null" {
		return nil
	}
	if err := json.Unmarshal(resp.Result, out); err != nil {
		return fmt.Errorf("decode daemon plugin %s response: %w", method, err)
	}
	return nil
}
