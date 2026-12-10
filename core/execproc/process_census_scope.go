package execproc

import "context"

// ProcessCensusScope identifies the observed group and unresolved descendants.
// It is evidence scope, not authority or an OS identity implementation.
type ProcessCensusScope struct {
	Leader ProcessIdentity
	// Owned carries the residual roster plus leader anchor, not a lifetime
	// genealogy. Census must cover every entry before absence can retire it.
	Owned []ProcessIdentity
}
type censusScopeKey struct{}

func WithProcessCensusScope(ctx context.Context, scope ProcessCensusScope) context.Context {
	return context.WithValue(ctx, censusScopeKey{}, scope)
}
func CensusScopeFromContext(ctx context.Context) (ProcessCensusScope, bool) {
	scope, ok := ctx.Value(censusScopeKey{}).(ProcessCensusScope)
	return scope, ok
}
