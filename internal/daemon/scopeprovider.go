package daemon

import "context"

// ScopeProvider supplies the daemon's current dispatch scope. Hosts provide a
// plugin-supplied implementation; the daemon never names domain concepts here.
type ScopeProvider interface {
	CurrentScope() []string
	Recompute(ctx context.Context) error
	OnItemComplete(ctx context.Context, itemKey, scopeID string) (scopeChanged bool, err error)
}
