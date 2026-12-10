package routing

import (
	"fmt"
	"sort"
	"sync"
)

// RouteRegistry holds the live set of registered Routes with owner-aware
// mutation and dispatch-snapshot-under-RLock semantics for in-flight safety.
//
// Mutation semantics (mirror internal/plugin.ToolsHandler from v7 P4):
//
//   - Register adds a Route; duplicate names error.
//   - ReplaceOwned atomically swaps a Route the named owner already owns;
//     errors on owner mismatch. In-flight dispatches that have already
//     snapshotted the dispatcher under the read lock complete on the old
//     closure; subsequent dispatches see the new closure.
//   - UnregisterOwner drops every Route owned by a given owner and returns
//     the removed names sorted. In-flight dispatches complete; subsequent
//     calls return UNKNOWN_TOOL.
//
// Goroutine safety:
//
//   - All public methods are safe for concurrent use.
//   - Register / ReplaceOwned / UnregisterOwner take the write lock.
//   - Lookup / Tools / Dispatch take the read lock only long enough to copy
//     the Registered value out of the map, then release the lock before
//     invoking the Dispatcher.
type RouteRegistry struct {
	mu     sync.RWMutex
	routes map[string]Registered
}

// NewRouteRegistry returns an empty RouteRegistry.
func NewRouteRegistry() *RouteRegistry {
	return &RouteRegistry{
		routes: make(map[string]Registered),
	}
}

// Register adds a Route. Returns an error if Name is empty, Dispatcher is
// nil, the Route's Schema fails to Flatten, or the Name is already
// registered.
//
// Schemas are parsed eagerly at Register time so a misconfigured plugin
// manifest fails to start instead of crashing on the user's first call.
func (r *RouteRegistry) Register(route Route) error {
	if route.Name == "" {
		return fmt.Errorf("routing.Register: Route.Name is required")
	}
	if route.Dispatcher == nil {
		return fmt.Errorf("routing.Register: Route.Dispatcher is required for tool %q", route.Name)
	}

	flattened, err := Flatten(route.Schema)
	if err != nil {
		return fmt.Errorf("routing.Register: tool %q: %w", route.Name, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.routes[route.Name]; ok {
		return fmt.Errorf("routing.Register: duplicate tool %q (existing owner: %q, new owner: %q)",
			route.Name, existing.Route.Owner, route.Owner)
	}
	r.routes[route.Name] = Registered{Route: route, Flattened: flattened}
	return nil
}

// ReplaceOwned atomically swaps the Route stored under route.Name with the
// supplied Route. Returns an error if the Route is not registered or if the
// existing Route's Owner does not match owner. The supplied Route's Owner
// field is overwritten to owner so the registry stays consistent.
//
// Used by hot-reload / mode-flip paths that want to refresh a dispatcher
// closure without going through UnregisterOwner + Register.
func (r *RouteRegistry) ReplaceOwned(owner string, route Route) error {
	if route.Name == "" {
		return fmt.Errorf("routing.ReplaceOwned: Route.Name is required")
	}
	if route.Dispatcher == nil {
		return fmt.Errorf("routing.ReplaceOwned: Route.Dispatcher is required for tool %q", route.Name)
	}

	flattened, err := Flatten(route.Schema)
	if err != nil {
		return fmt.Errorf("routing.ReplaceOwned: tool %q: %w", route.Name, err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	existing, ok := r.routes[route.Name]
	if !ok {
		return fmt.Errorf("routing.ReplaceOwned: tool %q is not registered", route.Name)
	}
	if existing.Route.Owner != owner {
		return fmt.Errorf("routing.ReplaceOwned: tool %q: owner mismatch (existing %q, requested %q)",
			route.Name, existing.Route.Owner, owner)
	}
	route.Owner = owner
	r.routes[route.Name] = Registered{Route: route, Flattened: flattened}
	return nil
}

// UnregisterOwner removes every Route whose Owner matches the supplied
// owner. The returned slice contains the names of the removed Routes sorted
// alphabetically. The empty owner string is a legitimate matcher and removes
// Routes registered without an Owner.
//
// Hot-reload semantics: in-flight dispatches that have already snapshotted
// the dispatcher under the read lock complete normally; only NEW dispatches
// after UnregisterOwner returns will fail with UNKNOWN_TOOL.
func (r *RouteRegistry) UnregisterOwner(owner string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var removed []string
	for name, reg := range r.routes {
		if reg.Route.Owner == owner {
			delete(r.routes, name)
			removed = append(removed, name)
		}
	}
	sort.Strings(removed)
	return removed
}

// Lookup returns the Registered entry for the named tool. The second return
// value distinguishes "not registered" from "registered with zero value".
func (r *RouteRegistry) Lookup(name string) (Registered, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok := r.routes[name]
	return reg, ok
}

// Tools returns a snapshot of every registered Route, sorted by Route.Name.
// The returned slice is a fresh allocation; callers may safely mutate it.
func (r *RouteRegistry) Tools() []Registered {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Registered, 0, len(r.routes))
	for _, reg := range r.routes {
		out = append(out, reg)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Route.Name < out[j].Route.Name
	})
	return out
}

// toolNamesLocked returns the sorted list of registered tool names. Caller
// must hold at least the read lock.
func (r *RouteRegistry) toolNamesLocked() []string {
	names := make([]string, 0, len(r.routes))
	for name := range r.routes {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// snapshotRoute copies the Registered value for tool under the read lock with
// a single deferred unlock. On a miss it also snapshots the sorted tool names
// for the UNKNOWN_TOOL error; on a hit names is nil so the hot path skips the
// sorted copy.
func (r *RouteRegistry) snapshotRoute(tool string) (reg Registered, names []string, ok bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	reg, ok = r.routes[tool]
	if !ok {
		names = r.toolNamesLocked()
	}
	return reg, names, ok
}
