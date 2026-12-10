package process

import (
	"context"
	"fmt"
)

// TransitionSubject is the generic entity shape seen by process preconditions.
// Raw carries the original caller value for plugin-owned checks that need
// plugin-specific fields.
type TransitionSubject struct {
	ID     string
	Status string
	Raw    any
}

// PreconditionFunc checks whether a precondition is met for a transition
// subject. It returns nil if the precondition passes, or an error describing
// why it fails.
//
// The signature is intentionally minimal: ctx + neutral subject. Plugins
// register PreconditionFuncs as closures that capture their own dependencies
// at registration time, so the process layer never sees domain-specific
// storage types. An earlier refactor dropped the legacy `stores PreconditionStores`
// parameter — its typed slot names (StatusLogStore, ReviewResultStore,
// ReleaseStore) leaked SDLC vocabulary into core process; the closure-capture
// pattern keeps the kernel entity-agnostic.
type PreconditionFunc func(ctx context.Context, subject TransitionSubject) error

// CommonNamespace is the fallback namespace for preconditions that apply to all
// process definitions. Process-scoped lookups check the process namespace first,
// then fall back to CommonNamespace.
const CommonNamespace = "common"

// PreconditionRegistry maps precondition names to their check functions,
// scoped by process name. Lookup falls back to the "common" namespace when
// a precondition is not found in the requested process namespace.
type PreconditionRegistry struct {
	// checks is keyed by namespace (process name or "common"), then by precondition name.
	checks map[string]map[string]PreconditionFunc
}

// NewPreconditionRegistry creates an empty registry with no built-in preconditions.
// Use Register to add preconditions scoped to a process name or to CommonNamespace.
func NewPreconditionRegistry() *PreconditionRegistry {
	return &PreconditionRegistry{
		checks: make(map[string]map[string]PreconditionFunc),
	}
}

// Register adds a precondition function under the given namespace and name.
// Use CommonNamespace to register a precondition available to all processes.
// Returns an error if fn is nil.
func (r *PreconditionRegistry) Register(namespace, name string, fn PreconditionFunc) error {
	if fn == nil {
		return fmt.Errorf("precondition %q/%q: nil function", namespace, name)
	}
	if r.checks[namespace] == nil {
		r.checks[namespace] = make(map[string]PreconditionFunc)
	}
	r.checks[namespace][name] = fn
	return nil
}

// HasPrecondition reports whether a precondition with the given name is
// registered for the process (including CommonNamespace fallback).
func (r *PreconditionRegistry) HasPrecondition(processName, name string) bool {
	if ns, ok := r.checks[processName]; ok {
		if _, ok := ns[name]; ok {
			return true
		}
	}
	if ns, ok := r.checks[CommonNamespace]; ok {
		if _, ok := ns[name]; ok {
			return true
		}
	}
	return false
}

// Lookup returns the precondition function for the given name, checking the
// process namespace first, then falling back to CommonNamespace.
func (r *PreconditionRegistry) Lookup(processName, name string) (PreconditionFunc, error) {
	// Check process-specific namespace first.
	if ns, ok := r.checks[processName]; ok {
		if f, ok := ns[name]; ok {
			return f, nil
		}
	}
	// Fall back to common namespace.
	if ns, ok := r.checks[CommonNamespace]; ok {
		if f, ok := ns[name]; ok {
			return f, nil
		}
	}
	return nil, fmt.Errorf("unknown precondition %q (process %q)", name, processName)
}
