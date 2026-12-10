package conformancetest

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// CheckGuardedEnqueueAcceptance submits one original envelope through a provider's
// real ingress and validates its complete acceptance acknowledgment. Providers can
// call this opt-in helper from tests or Fixture.Accept; Run does not require it.
// The caller owns fixture preparation, replay/effect counts and provider fencing.
func CheckGuardedEnqueueAcceptance(ctx context.Context, raw json.RawMessage, invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)) (daemonproto.EnqueueResult, error) {
	request, err := daemonproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return daemonproto.EnqueueResult{}, err
	}
	if invoke == nil {
		return daemonproto.EnqueueResult{}, fmt.Errorf("missing guarded enqueue invoker")
	}
	result, err := invoke(ctx, daemonproto.MethodEnqueue, raw)
	if err != nil {
		return daemonproto.EnqueueResult{}, err
	}
	return daemonproto.DecodeGuardedEnqueueResult(result, request)
}
