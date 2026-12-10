package plugin

import (
	"context"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
)

// ChainLocalGateFuncs composes multiple LocalGateFuncs into a single
// runner. Each function is consulted in order; the first to return
// handled=true wins. If none handle the gate, the chain returns
// (nil, false, nil) so the orchestrator falls through to its
// non-local routing.
//
// This lets the app-services bootstrap register both the verification
// and acceptance_check runners on a single orchestrator without
// either runner needing to know about the other.
//
// LocalGateFunc returns *coreresult.Result (the domain-neutral envelope);
// chain semantics are unchanged. Plugin-side runners build a
// review.ReviewResult internally and convert via review.ToCoreResult
// before returning.
func ChainLocalGateFuncs(fns ...process.LocalGateFunc) process.LocalGateFunc {
	return func(ctx context.Context, gateName string, artifact any) (*coreresult.Result, bool, error) {
		for _, fn := range fns {
			if fn == nil {
				continue
			}
			res, handled, err := fn(ctx, gateName, artifact)
			if handled || err != nil {
				return res, handled, err
			}
		}
		return nil, false, nil
	}
}
