package plugin

import (
	"context"
	"time"
)

// wireDeadlineKey carries an explicit per-request wire deadline that may differ
// from the context's own deadline. The stdio send path applies it to the request
// frame only when it is at least as tight as the context deadline.
type wireDeadlineKey struct{}

// WithWireDeadline returns a context that carries deadline as the explicit wire
// deadline for requests sent under it.
func WithWireDeadline(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, wireDeadlineKey{}, deadline)
}

// WireDeadline reports the explicit wire deadline carried by ctx, if any.
func WireDeadline(ctx context.Context) (time.Time, bool) {
	deadline, ok := ctx.Value(wireDeadlineKey{}).(time.Time)
	return deadline, ok
}
