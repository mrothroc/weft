// Package-level adapter inventory: the single source of truth for which
// adapter names the shipped host can actually instantiate.
//
// This list lives in internal/executor (the registry layer) rather than in
// internal/executor/builtins so that internal/daemon and internal/cli can
// consult it without importing the four concrete adapter implementations
// (claude, codex, opencode, pi) and their CLI-exec plumbing. In particular
// plugins/weft-local imports internal/daemon, so a daemon -> builtins edge
// would leak those implementations into the bundled plugin.
package executor

import (
	"sort"
	"strings"
)

// BuiltinAdapterNames lists the adapter factories the shipped host registers
// via internal/executor/builtins.Register on every surface. A name that is not
// here cannot be loaded from daemon.yaml: code or docs that offer an executor
// must be derived from this list, never hand-written, so the offer and the
// registry cannot drift apart.
//
// internal/executor/builtins has a test pinning a Register-ed registry's
// RegisteredAdapterNames() to exactly this list on both surfaces; that pin is
// what keeps the constant honest.
var BuiltinAdapterNames = []string{"claude", "codex", "opencode", "pi"}

// IsRegisteredAdapter reports whether name is one of the adapter names the
// shipped host can instantiate. It is the gate for every user-facing offer of
// an executor (the `enabled_executors` presets and `weft init`).
func IsRegisteredAdapter(name string) bool {
	for _, n := range BuiltinAdapterNames {
		if n == name {
			return true
		}
	}
	return false
}

// sortedBuiltinAdapterNames returns a sorted copy of BuiltinAdapterNames.
func sortedBuiltinAdapterNames() []string {
	names := append([]string(nil), BuiltinAdapterNames...)
	sort.Strings(names)
	return names
}

// SupportedAdaptersHint renders the user-facing "supported: ..." list. One
// producer, so the help text, the error text and the generated daemon.yaml
// header cannot drift from each other or from the registry.
func SupportedAdaptersHint() string {
	return strings.Join(sortedBuiltinAdapterNames(), ", ")
}

// ModelProvider derives the MODEL provider of an adapter's resolved model. A
// model that names its provider ("provider/model", as pi and opencode accept)
// yields that prefix — for example "openrouter" for
// "openrouter/deepseek/deepseek-v4.1-flash:nitro". Otherwise the adapter's
// single vendor is used: codex always runs openai, claude always anthropic. An
// adapter with no single provider notion (a bare opencode model, or stdio)
// returns the empty string, since naming one vendor there would be a fact this
// function cannot keep true.
func ModelProvider(adapter, model string) string {
	if provider, _, ok := strings.Cut(strings.TrimSpace(model), "/"); ok && provider != "" {
		return provider
	}
	switch adapter {
	case "codex":
		return "openai"
	case "claude":
		return "anthropic"
	default:
		return ""
	}
}
