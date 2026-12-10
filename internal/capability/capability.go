// Package capability provides a registry for tracking what capabilities
// are available in the running weft instance. Plugins register capabilities
// on activation; the MCP server and gate system query the registry to
// determine which tools and actions are available.
package capability

import (
	"fmt"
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
	Name            string // Unique name, e.g. "storage:cloud", "review:design".
	Category        string // Functional area for display/reporting.
	Trust           Trust  // Data residency.
	Source          string // Plugin that registered this capability.
	Component       string // Owning plugin component.
	DiscoverySource string // Plugin discovery tier.
	SourceRank      int    // Canonical plugin source precedence; zero for unranked callers.
	Label           string // Human-readable description, e.g. "Data stored in BigQuery".
}

// Sovereignty returns "LOCAL" if all capabilities are TrustLocal,
// "CLOUD" if any capability is TrustCloud.
func (r *Registry) Sovereignty() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, c := range r.caps {
		if c.Trust == TrustCloud {
			return "CLOUD"
		}
	}
	return "LOCAL"
}

// Registry is a thread-safe store of active capabilities.
type Registry struct {
	mu            sync.RWMutex
	caps          map[string]Capability
	contributions map[string]map[string]Capability
	listeners     []func()
}

// New creates an empty Registry.
func New() *Registry {
	return &Registry{caps: make(map[string]Capability), contributions: make(map[string]map[string]Capability)}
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
			return fmt.Errorf("conflicting capability declaration %q from %q/%q", c.Name, c.Source, c.Component)
		}
		next[key] = c
	}
	r.mu.Lock()
	if r.contributions == nil {
		r.contributions = make(map[string]map[string]Capability)
	}
	r.contributions[namespace] = next
	r.resolveLocked()
	listeners := append([]func(){}, r.listeners...)
	r.mu.Unlock()
	notify(listeners)
	return nil
}

func (r *Registry) resolveLocked() {
	r.caps = make(map[string]Capability)
	// Namespace order resolves an otherwise identical contributor deterministically.
	namespaces := make([]string, 0, len(r.contributions))
	for ns := range r.contributions {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	for _, ns := range namespaces {
		for _, c := range r.contributions[ns] {
			old, ok := r.caps[c.Name]
			if !ok || Precedes(c, old) {
				r.caps[c.Name] = c
			}
		}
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

// All returns a snapshot of all registered capabilities.
func (r *Registry) All() []Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Capability, 0, len(r.caps))
	for _, c := range r.caps {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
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
