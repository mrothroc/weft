package registry

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/routing"
)

// DomainRegistry is the host-side wiring primitive that installs the
// neutral entity contract and routing contract into the runtime.
//
// A zero-value DomainRegistry is a valid no-op: ProviderFor returns
// (nil, false), Kinds returns an empty slice, and Routes returns nil.
// This is the walking-skeleton starting state — existing services run
// unchanged.
//
// The registry is safe for concurrent use. Providers and Routes are
// installed at construction time; mutation after New returns is not
// supported (the runtime constructs one registry per startup and replaces
// it wholesale on plugin reload).
type DomainRegistry struct {
	mu        sync.RWMutex
	providers []entity.Provider
	byKind    map[entity.Kind]entity.Provider
	// sortedKinds is the pre-computed sorted list of every Kind that
	// some registered Provider backs. Kinds() returns a copy of this
	// slice so callers cannot mutate the registry's internal state.
	// Pre-sorting at construction time avoids re-sorting on every
	// Kinds() call (the registry is immutable after New returns).
	sortedKinds []entity.Kind
	routes      *routing.RouteRegistry
}

// Option configures a DomainRegistry at construction time.
type Option func(*config)

// config is the internal builder state collected by Options before New
// validates and freezes the registry.
type config struct {
	providers []entity.Provider
	routes    *routing.RouteRegistry
}

// WithProvider registers a single entity.Provider. May be supplied
// multiple times. Providers contributing the same Kind cause New to
// return an error.
func WithProvider(p entity.Provider) Option {
	return func(c *config) {
		if p == nil {
			return
		}
		c.providers = append(c.providers, p)
	}
}

// WithProviders registers a slice of entity.Providers in one call. Nil
// entries are skipped.
func WithProviders(ps []entity.Provider) Option {
	return func(c *config) {
		for _, p := range ps {
			if p == nil {
				continue
			}
			c.providers = append(c.providers, p)
		}
	}
}

// WithRoutes installs the host-owned routing.RouteRegistry. Supplying nil
// is equivalent to omitting the option (registry has no routes).
func WithRoutes(r *routing.RouteRegistry) Option {
	return func(c *config) {
		c.routes = r
	}
}

// New constructs a DomainRegistry from the supplied Options.
//
// Validation:
//
//   - Each Provider's Kinds() list must be non-empty (otherwise the
//     provider could never be dispatched to — that is a configuration
//     bug, not a contract zero-case).
//   - No two registered providers may claim the same Kind. The error
//     message names every conflicting Kind so the operator can find the
//     duplicate manifest entry.
//
// New(nil-equivalent) — i.e. New() with no options — returns a valid
// empty DomainRegistry that callers can install as a no-op.
func New(opts ...Option) (*DomainRegistry, error) {
	c := &config{}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}

	byKind := map[entity.Kind]entity.Provider{}
	conflicts := map[entity.Kind][]int{}
	for idx, p := range c.providers {
		kinds := p.Kinds()
		if len(kinds) == 0 {
			return nil, fmt.Errorf("registry.New: provider[%d] declares no Kinds; every Provider must back at least one Kind", idx)
		}
		seen := map[entity.Kind]bool{}
		for _, k := range kinds {
			if k == "" {
				return nil, fmt.Errorf("registry.New: provider[%d] declares an empty Kind", idx)
			}
			if seen[k] {
				return nil, fmt.Errorf("registry.New: provider[%d] declares duplicate Kind %q in its own Kinds() list", idx, k)
			}
			seen[k] = true
			if _, taken := byKind[k]; taken {
				conflicts[k] = append(conflicts[k], idx)
				continue
			}
			byKind[k] = p
		}
	}
	if len(conflicts) > 0 {
		return nil, conflictError(conflicts)
	}

	sortedKinds := make([]entity.Kind, 0, len(byKind))
	for k := range byKind {
		sortedKinds = append(sortedKinds, k)
	}
	sort.Slice(sortedKinds, func(i, j int) bool { return sortedKinds[i] < sortedKinds[j] })

	return &DomainRegistry{
		providers:   append([]entity.Provider(nil), c.providers...),
		byKind:      byKind,
		sortedKinds: sortedKinds,
		routes:      c.routes,
	}, nil
}

// conflictError builds a deterministic error naming every duplicated
// Kind. The sort ensures stable messages across map iteration orders.
func conflictError(conflicts map[entity.Kind][]int) error {
	keys := make([]string, 0, len(conflicts))
	for k := range conflicts {
		keys = append(keys, string(k))
	}
	sort.Strings(keys)
	for i, key := range keys {
		keys[i] = fmt.Sprintf("%q", key)
	}
	return fmt.Errorf("registry.New: duplicate EntityKind(s) registered: %s (multiple providers claim the same Kind; check plugin manifest components.entities.config.kinds)", strings.Join(keys, ", "))
}

// Providers returns a snapshot of every registered Provider in
// registration order. The returned slice is a fresh allocation; callers
// may safely mutate it.
//
// On a zero-value DomainRegistry this returns an empty slice (never nil
// in the receiver path; nil only when the receiver itself is nil).
func (r *DomainRegistry) Providers() []entity.Provider {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]entity.Provider, len(r.providers))
	copy(out, r.providers)
	return out
}

// ProviderFor returns the Provider that backs the supplied Kind, plus
// true when one is registered. Returns (nil, false) when the registry is
// nil, zero-value, or the Kind is not owned by any registered Provider.
func (r *DomainRegistry) ProviderFor(kind entity.Kind) (entity.Provider, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.byKind[kind]
	return p, ok
}

// Kinds returns the sorted list of every Kind backed by some registered
// Provider. Useful for diagnostics and for the host's "what entity kinds
// are available?" listings. The returned slice is a fresh allocation;
// callers may safely mutate it.
//
// The sort is pre-computed at construction time so callers may invoke
// Kinds() in a hot path without re-sorting overhead.
//
// On a zero-value DomainRegistry this returns an empty slice.
func (r *DomainRegistry) Kinds() []entity.Kind {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]entity.Kind, len(r.sortedKinds))
	copy(out, r.sortedKinds)
	return out
}

// Routes returns the host-owned *routing.RouteRegistry installed at
// construction time. Returns nil when the registry was constructed
// without WithRoutes (the no-op case).
//
// Callers (CLI / MCP) call Routes().Dispatch(...) directly; the
// DomainRegistry deliberately does not proxy Dispatch so the routing
// contract's OODA error shape passes through unchanged.
func (r *DomainRegistry) Routes() *routing.RouteRegistry {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.routes
}

// HasRoutes reports whether the registry was constructed with a
// routing.RouteRegistry. Used by callers that want to fall back to a
// legacy dispatcher when no routing contract is wired.
func (r *DomainRegistry) HasRoutes() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.routes != nil
}

// IsEmpty reports whether the registry has neither providers nor routes
// installed. The walking-skeleton default state is empty; callers that
// want to assert the no-op wiring is active check IsEmpty.
func (r *DomainRegistry) IsEmpty() bool {
	if r == nil {
		return true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.providers) == 0 && r.routes == nil
}
