// Package capability provides a registry for tracking what capabilities
// are available in the running weft instance. Plugins register capabilities
// on activation; the MCP server and gate system query the registry to
// determine which tools and actions are available.
package capability

import (
	"fmt"
	"slices"
	"sort"
	"sync"
)

// Trust indicates the data-residency trust level of a capability.
type Trust int

const (
	TrustLocal Trust = iota // Data stays on the local machine.
	TrustCloud              // Data may leave the machine (cloud APIs).
)

func (t Trust) String() string {
	switch t {
	case TrustLocal:
		return "local"
	case TrustCloud:
		return "cloud"
	default:
		return "unknown"
	}
}

const (
	Storage    = "storage"    // Persistent data storage.
	Processing = "processing" // Compute / AI inference.
	Auth       = "auth"       // Authentication flows.
	Review     = "review"     // Design / code / plan reviews.
	Worker     = "worker"     // Remote task execution via C2 backend.
)

// Capability describes a single feature provided by a plugin.
type Capability struct {
	Composable      bool   // All manifest contributors must agree to expose multiple providers.
	Name            string // Unique name, e.g. "storage:cloud", "review:design".
	Category        string // Functional area for display/reporting.
	Trust           Trust  // Data residency.
	Source          string // Plugin that registered this capability.
	Component       string // Owning plugin component.
	DiscoverySource string // Plugin discovery tier.
	SourceRank      int    // Canonical plugin source precedence; zero for unranked callers.
	Label           string // Human-readable description, e.g. "Data stored in BigQuery".
}

// ConflictError identifies incompatible active declarations.
type ConflictError struct {
	Name          string
	First, Second Capability
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("conflicting capability declaration %q from %q/%q (composable=%t) and %q/%q (composable=%t)", e.Name, e.First.Source, e.First.Component, e.First.Composable, e.Second.Source, e.Second.Component, e.Second.Composable)
}

// Providers returns the ordered effective providers, or nil for an absent name.
func (r *Registry) Providers(name string) []Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.caps[name])
}

// Sovereignty returns "LOCAL" if all capabilities are TrustLocal,
// "CLOUD" if any capability is TrustCloud.
func (r *Registry) Sovereignty() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, providers := range r.caps {
		for _, c := range providers {
			if c.Trust == TrustCloud {
				return "CLOUD"
			}
		}
	}
	return "LOCAL"
}

// Registry is a thread-safe store of active capabilities.
type Registry struct {
	mu            sync.RWMutex
	caps          map[string][]Capability
	contributions map[string]map[string]Capability
	listeners     []func()
}

// New creates an empty Registry.
func New() *Registry {
	return &Registry{caps: make(map[string][]Capability), contributions: make(map[string]map[string]Capability)}
}

// Register replaces any earlier direct registration of the same name.
// Namespace contributions remain independent: higher source rank wins, then
// ascending provider and component names. Ranked manifests supersede unranked
// direct registrations; removing a manifest reveals the latest direct record.
func (r *Registry) Register(cap Capability) {
	r.mu.Lock()
	if r.contributions == nil {
		r.contributions = make(map[string]map[string]Capability)
	}
	if r.contributions["direct"] == nil {
		r.contributions["direct"] = make(map[string]Capability)
	}
	r.contributions["direct"][cap.Name] = cap
	r.resolveLocked()
	listeners := append([]func(){}, r.listeners...)
	r.mu.Unlock()
	notify(listeners)
}

func contributorKey(c Capability) string { return c.Source + "\x00" + c.Component + "\x00" + c.Name }

// Precedes reports whether a strictly outranks b for the same capability name.
// Higher SourceRank wins; equal ranks tie-break by ascending Source (plugin id),
// then ascending Component. It is the single ordering used by Registry
// resolution and by the component router's capability lookup, so the winner of
// a shared capability cannot differ between the two surfaces.
func Precedes(a, b Capability) bool {
	if a.SourceRank != b.SourceRank {
		return a.SourceRank > b.SourceRank
	}
	if a.Source != b.Source {
		return a.Source < b.Source
	}
	return a.Component < b.Component
}

// ReplaceNamespace publishes a complete contributor snapshot atomically. Conflicting
// declarations by one contributor are refused without changing the previous snapshot.
func (r *Registry) ReplaceNamespace(namespace string, caps []Capability) error {
	next := make(map[string]Capability)
	for _, c := range caps {
		key := contributorKey(c)
		if old, ok := next[key]; ok && old != c {
			return &ConflictError{c.Name, old, c}
		}
		next[key] = c
	}
	r.mu.Lock()
	if r.contributions == nil {
		r.contributions = make(map[string]map[string]Capability)
	}
	if err := r.validateLocked(namespace, next); err != nil {
		r.mu.Unlock()
		return err
	}
	r.contributions[namespace] = next
	r.resolveLocked()
	listeners := append([]func(){}, r.listeners...)
	r.mu.Unlock()
	notify(listeners)
	return nil
}

// Check the complete candidate before publishing anything. Direct registrations
// are fallbacks and never participate in manifest agreement.
func (r *Registry) validateLocked(namespace string, next map[string]Capability) error {
	if namespace == "direct" {
		return nil
	}
	byName := make(map[string]Capability)
	for ns, entries := range r.contributions {
		if ns == namespace || ns == "direct" {
			continue
		}
		for key, c := range entries {
			if other, ok := next[key]; ok && (other.Composable || c.Composable) && other != c {
				return &ConflictError{c.Name, c, other}
			}
			byName[c.Name] = c
		}
	}
	for _, c := range next {
		if prev, ok := byName[c.Name]; ok && prev.Composable != c.Composable {
			return &ConflictError{c.Name, prev, c}
		}
		byName[c.Name] = c
	}
	return nil
}

func (r *Registry) resolveLocked() {
	r.caps = make(map[string][]Capability)
	// Namespace order breaks exact scalar ties. Composable duplicates across
	// namespaces agree by validation and are collapsed after sorting.
	names := make([]string, 0, len(r.contributions))
	for ns := range r.contributions {
		names = append(names, ns)
	}
	sort.Strings(names)
	// Keep direct registrations in scalar resolution only. They are a
	// fallback even when a direct caller happens to set Composable.
	multi := make(map[string][]Capability)
	for _, ns := range names {
		for _, c := range r.contributions[ns] {
			if ns != "direct" && c.Composable {
				multi[c.Name] = append(multi[c.Name], c)
				continue
			}
			if current := r.caps[c.Name]; len(current) == 0 || Precedes(c, current[0]) {
				r.caps[c.Name] = []Capability{c}
			}
		}
	}
	for name, list := range multi {
		sort.Slice(list, func(i, j int) bool { return Precedes(list[i], list[j]) })
		r.caps[name] = slices.Compact(list)
	}
}

func notify(listeners []func()) {
	for _, fn := range listeners {
		if fn != nil {
			fn()
		}
	}
}

// Unregister removes every contribution with this name, preserving the legacy API.
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	_, existed := r.caps[name]
	for _, entries := range r.contributions {
		for key, c := range entries {
			if c.Name == name {
				delete(entries, key)
			}
		}
	}
	r.resolveLocked()
	listeners := append([]func(){}, r.listeners...)
	r.mu.Unlock()
	if existed {
		notify(listeners)
	}
}

// Has returns true if a capability with the given name is registered.
func (r *Registry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.caps[name]
	return ok
}

// All returns one primary per name, sorted by name.
func (r *Registry) All() []Capability { return r.snapshot(false) }

// AllProviders includes effective secondary records in precedence order.
func (r *Registry) AllProviders() []Capability { return r.snapshot(true) }

func (r *Registry) snapshot(all bool) []Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Capability, 0, len(r.caps))
	for _, list := range r.caps {
		if !all {
			list = list[:1]
		}
		out = append(out, list...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// OnChange registers a callback that fires whenever capabilities are
// registered or unregistered. Returns an unsubscribe function.
func (r *Registry) OnChange(fn func()) func() {
	r.mu.Lock()
	r.listeners = append(r.listeners, fn)
	idx := len(r.listeners) - 1
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		// Nil-out to avoid slice reallocation; listener count is small.
		if idx < len(r.listeners) {
			r.listeners[idx] = nil
		}
	}
}

// Contributions returns the full contributor snapshot, including superseded records.
func (r *Registry) Contributions() []Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Capability
	for _, entries := range r.contributions {
		for _, c := range entries {
			out = append(out, c)
		}
	}
	return out
}
