// Package plugin provides the host-side plugin system.
// This file defines the canonical review-context helpers used by the
// gate-router and related SDLC adapters. These functions propagate
// review-specific session metadata through a context.Context without
// coupling the core plugin protocol to SDLC vocabulary.
//
// The backcompat copies in core/plugin/transport.go were deleted in R2 Phase 2
// (SHIP-TOGETHER cutover). These internal/plugin definitions are now the sole
// canonical home; re-declaring them elsewhere in core/ is rejected by
// lint-core-purity.
package plugin

import "context"

// reviewFocusContextKey is the context key type for the review focus scope.
type reviewFocusContextKey struct{}

// WithReviewFocus returns a context that carries a session-level focus hint
// for cloud code reviews. The focus value is forwarded to the cloud session
// as a session parameter — it is NOT part of the opaque payload bytes, so
// the source fingerprint computed over those bytes is unaffected.
// The "all" value is treated as no-op by convention; callers should only
// inject non-empty, non-"all" values.
// purity-allow:canonical-definition
func WithReviewFocus(ctx context.Context, focus string) context.Context {
	return context.WithValue(ctx, reviewFocusContextKey{}, focus)
}

// ReviewFocusFromContext extracts the review focus hint from the context,
// or returns "" if none was set.
// purity-allow:canonical-definition
func ReviewFocusFromContext(ctx context.Context) string {
	s, _ := ctx.Value(reviewFocusContextKey{}).(string)
	return s
}

// ReviewRoute carries review metadata that is outside the opaque artifact
// payload but needed by provider-side routers to choose the correct workflow.
// purity-allow:canonical-definition
type ReviewRoute struct {
	Type string
	Root string
}

type reviewRouteContextKey struct{}

// WithReviewRoute returns a context that carries generic review route
// metadata. Empty fields are ignored by routers.
// purity-allow:canonical-definition
func WithReviewRoute(ctx context.Context, route ReviewRoute) context.Context {
	return context.WithValue(ctx, reviewRouteContextKey{}, route)
}

// ReviewRouteFromContext extracts generic review route metadata from ctx.
// purity-allow:canonical-definition
func ReviewRouteFromContext(ctx context.Context) (ReviewRoute, bool) {
	route, ok := ctx.Value(reviewRouteContextKey{}).(ReviewRoute)
	return route, ok
}
