package sdlccontract

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
)

// workflowsFS holds the four canonical lifecycle YAML files.
//
//go:embed workflows/*.yaml
var workflowsFS embed.FS

// names lists the canonical lifecycle names that this contract publishes.
// It is the authoritative set: any name not in this list is rejected by Read
// and MustRead even if a YAML file with that name happens to be embedded.
var names = []string{
	"design-lifecycle",
	"escalation-lifecycle",
	"release-lifecycle",
	"software-engineering",
}

// nameSet is the membership form of names, built once at init for O(1) lookup.
var nameSet = func() map[string]struct{} {
	out := make(map[string]struct{}, len(names))
	for _, n := range names {
		out[n] = struct{}{}
	}
	return out
}()

// ErrUnknownLifecycle is returned by Read when the requested name is not one
// of the canonical lifecycles published by this contract. Callers can use
// errors.Is to distinguish this from filesystem-level errors.
var ErrUnknownLifecycle = errors.New("sdlccontract: unknown lifecycle name")

// FS returns the embedded contract filesystem. Files live under "workflows/"
// (e.g. "workflows/software-engineering.yaml"). The returned fs.FS is
// read-only and safe to share across goroutines.
func FS() fs.FS {
	return workflowsFS
}

// Read returns the raw YAML bytes for the named lifecycle. Valid names are
// the four returned by Names(). Returns ErrUnknownLifecycle for names not in
// that set; the YAML files themselves are guaranteed to exist by package
// tests.
func Read(name string) ([]byte, error) {
	if _, ok := nameSet[name]; !ok {
		return nil, fmt.Errorf("%w: %q (valid: %s)", ErrUnknownLifecycle, name, strings.Join(names, ", "))
	}
	data, err := workflowsFS.ReadFile("workflows/" + name + ".yaml")
	if err != nil {
		// This branch should be unreachable in a well-formed module — the
		// package test verifies every name in Names() resolves to a real
		// embedded file. Surface as wrapped error rather than panic so a
		// hand-edited build (which the test would catch in CI) still gets
		// an actionable diagnostic.
		return nil, fmt.Errorf("sdlccontract: read embedded %q: %w", name, err)
	}
	return data, nil
}

// MustRead returns the YAML bytes for the named lifecycle and panics on
// error. Use at package-init time where a missing lifecycle is a build-time
// fatal condition (e.g. a package-level var initializer).
func MustRead(name string) []byte {
	data, err := Read(name)
	if err != nil {
		panic(fmt.Sprintf("sdlccontract.MustRead: %v", err))
	}
	return data
}

// Names returns the canonical lifecycle names in deterministic alphabetical
// order. The returned slice is a copy; callers may modify it safely.
func Names() []string {
	out := make([]string, len(names))
	copy(out, names)
	sort.Strings(out)
	return out
}
