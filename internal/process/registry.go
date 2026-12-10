package process

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// CommonProcess is the namespace for gates shared across all processes.
// Gates registered here are available as fallbacks when a process-specific
// lookup does not find the gate.
const CommonProcess = "_common"

// GateRegistry maps gate names from process YAML to gate implementations.
// Gates are scoped by process name, allowing different processes to use
// different gate sets. When a gate is not found for a specific process,
// the registry falls back to the CommonProcess namespace.
//
// Cloud gates are always registered in the CommonProcess namespace since
// they are provided by cloud plugins and apply to any process.
//
// Gate implementations are registered via RegisterGates (generic).
//
// All public methods are safe for concurrent use.
type GateRegistry struct {
	mu       sync.RWMutex
	families map[string]map[string]map[string]GateFactory // family → process → name → factory
	// familyOrder records family names in first-registration order. It is the
	// single source of deterministic cross-family iteration order: core treats
	// every family name as opaque and never enumerates a hard-coded family set.
	// Plugins declare the intended ordering implicitly via the sequence of their
	// RegisterGates calls (registration-derived ordering). When the same gate
	// name is registered in multiple families, the family registered first wins.
	familyOrder []string
	cloudGates  map[string]bool
}

// GateLookup identifies the family that supplied a registry match.
type GateLookup struct {
	Family  string
	Factory GateFactory
}

// NewGateRegistry creates an empty registry. Populate it by calling
// RegisterGates or the family-specific Register*Gates shims.
func NewGateRegistry() *GateRegistry {
	return &GateRegistry{
		families:   make(map[string]map[string]map[string]GateFactory),
		cloudGates: make(map[string]bool),
	}
}

// RegisterGates adds gate factories for a specific family and process.
// family is an opaque plugin-owned string (e.g. "design", "code", "plan");
// core never enumerates the set of valid family names.
// If the family is not yet known to this registry, it is created on demand.
func (r *GateRegistry) RegisterGates(family, processName string, gates map[string]GateFactory) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.families[family]; !ok {
		r.families[family] = make(map[string]map[string]GateFactory)
		r.familyOrder = append(r.familyOrder, family)
	}
	if _, ok := r.families[family][processName]; !ok {
		r.families[family][processName] = make(map[string]GateFactory)
	}
	for name, factory := range gates {
		r.families[family][processName][name] = factory
	}
}

// RegisterCloudGates registers cloud-only gate names in the common namespace.
func (r *GateRegistry) RegisterCloudGates(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, name := range names {
		r.cloudGates[name] = true
	}
}

// IsCloudGate reports whether the named gate is a cloud-only gate.
func (r *GateRegistry) IsCloudGate(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cloudGates[name]
}

// lookupInFamily searches a single family's gate map for (processName, name),
// falling back to CommonProcess. Caller must hold at least r.mu.RLock.
func (r *GateRegistry) lookupInFamily(family, processName, name string) (GateFactory, bool) {
	fm, ok := r.families[family]
	if !ok {
		return nil, false
	}
	if m, ok := fm[processName]; ok {
		if f, ok := m[name]; ok {
			return f, true
		}
	}
	if processName != CommonProcess {
		if m, ok := fm[CommonProcess]; ok {
			if f, ok := m[name]; ok {
				return f, true
			}
		}
	}
	return nil, false
}

// LookupGate returns the named gate across all families for a process. This is
// the JSON/MCP path: the external request names one gate, so the registry does
// one lookup instead of the handler repeating family-specific fall-through.
//
// Families are searched in registration order (the order in which each family
// was first passed to RegisterGates). Core holds no hard-coded family set, so
// the ordering is entirely plugin-declared/registration-derived. The search is
// fully deterministic for every family — including plugin-registered ones — so
// when the same gate name exists in multiple families, the family registered
// first wins, repeatably.
func (r *GateRegistry) LookupGate(processName, name string) (GateLookup, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, family := range r.familyOrder {
		if f, ok := r.lookupInFamily(family, processName, name); ok {
			return GateLookup{Family: family, Factory: f}, nil
		}
	}
	return GateLookup{}, fmt.Errorf("unknown gate %q for process %q; available gates: %s", name, processName, r.availableNamesForProcessLocked(processName))
}

// LookupGateInFamily returns the named gate within a specific family for a
// process. Falls back to CommonProcess if not found in the given process.
func (r *GateRegistry) LookupGateInFamily(family, processName, name string) (GateFactory, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if f, ok := r.lookupInFamily(family, processName, name); ok {
		return f, nil
	}
	return nil, fmt.Errorf("unknown %s gate %q for process %q; available gates: %s", family, name, processName, r.availableNamesForProcessLocked(processName))
}

// HasGate reports whether the name is registered in any family for
// the given process (including CommonProcess fallback and cloud gates).
func (r *GateRegistry) HasGate(processName, name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for family := range r.families {
		if _, ok := r.lookupInFamily(family, processName, name); ok {
			return true
		}
	}
	return r.cloudGates[name]
}

// AvailableGates returns all registered gate names across all processes,
// sorted alphabetically.
func (r *GateRegistry) AvailableGates() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := make(map[string]bool)
	for _, fm := range r.families {
		for _, m := range fm {
			for n := range m {
				seen[n] = true
			}
		}
	}
	for n := range r.cloudGates {
		seen[n] = true
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// AvailableGatesForProcess returns gate names available for a specific process,
// including CommonProcess fallback gates and cloud gates.
func (r *GateRegistry) AvailableGatesForProcess(processName string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.availableGatesForProcessLocked(processName)
}

// availableGatesForProcessLocked requires the caller to hold at least r.mu.RLock.
func (r *GateRegistry) availableGatesForProcessLocked(processName string) []string {
	seen := make(map[string]bool)
	for _, fm := range r.families {
		if m, ok := fm[processName]; ok {
			for n := range m {
				seen[n] = true
			}
		}
		if processName != CommonProcess {
			if m, ok := fm[CommonProcess]; ok {
				for n := range m {
					seen[n] = true
				}
			}
		}
	}
	for n := range r.cloudGates {
		seen[n] = true
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// availableNamesForProcessLocked requires the caller to hold at least r.mu.RLock.
func (r *GateRegistry) availableNamesForProcessLocked(processName string) string {
	return strings.Join(r.availableGatesForProcessLocked(processName), ", ")
}
