// Package lintvocab is the single source of truth for domain vocabulary
// referenced by structural / purity lint tests.
//
// An earlier refactor enforces a "core is a domain-neutral runner" invariant.
// Several test sites scan production code to make sure SDLC vocabulary stays
// out of core paths. Each site used to embed its own hardcoded vocabulary
// list, which meant adding a new SDLC entity (or extending an existing one)
// required hunting down every scanner. A later code review flagged the
// duplication in:
//
//   - internal/cli/pluginproxy/integration_test.go ::
//     assertPluginproxyProductionHasNoSDLCCommands
//   - internal/app/plugin_precedence_composition_test.go ::
//     TestInternalMCPHasNoSDLCDomainImplementations
//
// Both sites now import this package so the vocabulary is declared in
// exactly one place.
//
// Note on scope: lintvocab is a TEST/LINT helper, NOT production code.
// Hosting SDLC names here is fine — the invariant is about keeping
// SDLC vocabulary out of the runtime (proxy, dispatcher, MCP catalog,
// storage), not eradicating SDLC names from the test surface.
package lintvocab

import (
	"regexp"
	"strings"
)

// SDLCEntityNames is the canonical, capitalized list of SDLC domain
// entities extracted out of core. The naming matches the type prefixes
// that historically lived in internal/mcp (e.g. TasksTool, ReleasesTool)
// and the cobra subcommand variable names (tasksCmd, releasesCmd). When
// a new SDLC entity ships in a plugin AND lint scanners need to be aware
// of it, add the singular, capitalized form here.
//
// The list is intentionally short: only the names production code
// touched before the entity extraction. Plugin-only entities (decisions,
// knowledge, etc.) were never wired into core MCP, so they don't need
// purity scanning.
var SDLCEntityNames = []string{
	"Tasks",
	"Releases",
	"Epics",
	"Journeys",
	"Designs",
	"Projects",
}

// sdlcToolTypeRegex and sdlcCmdVariableRegex are compiled once at package
// init from SDLCEntityNames. The patterns are fixed for the life of the
// process (SDLCEntityNames is a const-like slice), so there is no reason to
// recompile them on every scanner invocation.
var (
	sdlcToolTypeRegex = regexp.MustCompile(`\b(` + strings.Join(SDLCEntityNames, "|") + `)Tool\b`)

	sdlcCmdVariableRegex = regexp.MustCompile(func() string {
		lowered := make([]string, 0, len(SDLCEntityNames))
		for _, name := range SDLCEntityNames {
			lowered = append(lowered, strings.ToLower(name)+"Cmd")
		}
		return strings.Join(lowered, "|")
	}())
)

// SDLCToolTypeRegex matches the historical core tool-type names
// (TasksTool, ReleasesTool, …) the structural purity scanners look
// for. Used by both internal/cli/pluginproxy and internal/app lint
// tests.
//
// The regex is built from SDLCEntityNames so adding a new entity
// updates every scanner in lockstep. The compiled value is cached at
// package init; callers receive the shared pointer.
func SDLCToolTypeRegex() *regexp.Regexp {
	return sdlcToolTypeRegex
}

// SDLCCmdVariableRegex matches the historical cobra subcommand
// variable names (tasksCmd, releasesCmd, …) the pluginproxy purity
// scanner looks for. The names are lowercased plus "Cmd" so the regex
// derives from SDLCEntityNames the same way the type regex does. The
// compiled value is cached at package init; callers receive the shared
// pointer.
func SDLCCmdVariableRegex() *regexp.Regexp {
	return sdlcCmdVariableRegex
}
