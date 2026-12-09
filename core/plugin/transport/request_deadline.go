package transport

import (
	"context"

	"wefthq.dev/weft/core/timefmt"
)

// RequestContext derives one invocation's lifetime without cancelling the server.
// Empty deadlines retain legacy behavior. Nonempty deadlines must be canonical
// timefmt.Format values; this does not tighten timefmt.Parse's legacy contract.
// Callers must cancel the returned child after handling the request.
func RequestContext(parent context.Context, req Request) (context.Context, context.CancelFunc, error) {
	parent, err := WithRequestRuntimeContext(parent, req.RuntimeContext)
	if err != nil {
		return nil, nil, err
	}
	if req.Deadline == "" {
		ctx, cancel := context.WithCancel(parent)
		return ctx, cancel, nil
	}
	deadline, err := timefmt.Parse(req.Deadline)
	if err != nil || timefmt.Format(deadline) != req.Deadline {
		return nil, nil, &ProtocolError{Code: ProtocolCodeInvalidRequest, Message: "deadline must be an absolute UTC instant encoded with timefmt.Format"}
	}
	ctx, cancel := context.WithDeadline(parent, deadline)
	return ctx, cancel, nil
}
