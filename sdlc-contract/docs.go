package sdlccontract

import (
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// docsFS holds the canonical SDLC documentation-topic markdown bodies. These
// are the single source of truth for the shared SDLC doc topics that every weft
// SDLC plugin surfaces via `weft docs get topic=<name>`. weft-local and the
// cloud plugin both source their bodies from here so the two docs surfaces
// cannot drift.
//
//go:embed docs/*.md
var docsFS embed.FS

// Doc is a shared SDLC documentation topic published by this contract: its
// stable topic name and the one-line description plugins show in
// `weft docs list`.
type Doc struct {
	Name        string
	Description string
}

// sdlcDocs is the authoritative set of shared SDLC doc topics this contract
// publishes, in deterministic (declared) order. It spans both the SDLC planning
// topics (release-planning, design-documents, acceptance-criteria,
// dependency-management) and the SDLC agent/lifecycle topics (task-lifecycle,
// agent-onboarding, agent-supervision, planning-workflow) — every SDLC plugin
// surfaces the identical set. Descriptions live here so both plugins' manifests
// derive their topic descriptions from one source; parity tests pin the
// manifests to these values.
var sdlcDocs = []Doc{
	{Name: "release-planning", Description: "Breaking work into releases, epics, journeys, and tasks with WSJF prioritization"},
	{Name: "design-documents", Description: "Design document schema, required sections, and review process"},
	{Name: "acceptance-criteria", Description: "Writing acceptance criteria that LLM agents can verify objectively"},
	{Name: "dependency-management", Description: "Task and release dependency chains - when to link, direction, validation"},
	{Name: "task-lifecycle", Description: "Task status transitions, claiming, progress logging, design enforcement"},
	{Name: "agent-onboarding", Description: "How a spawned agent orients itself, discovers tools, and logs progress"},
	{Name: "agent-supervision", Description: "Spawning agents to burn down tasks, monitoring progress, and verifying completion"},
	{Name: "planning-workflow", Description: "Turn a design conversation into structured releases, tasks, dependencies, and KB decisions"},
	{Name: "release-deploy-ceremony", Description: "Release deploy ceremony: the planned->in_progress->deployed lifecycle and the structural release_shipped gate"},
}

// docNameSet is the membership form of the published doc names, built once for
// O(1) lookup in ReadDoc.
var docNameSet = func() map[string]struct{} {
	out := make(map[string]struct{}, len(sdlcDocs))
	for _, d := range sdlcDocs {
		out[d.Name] = struct{}{}
	}
	return out
}()

// ErrUnknownDoc is returned by ReadDoc when the requested name is not one of
// the SDLC doc topics published by this contract. Callers can use errors.Is to
// distinguish this from filesystem-level errors. Mirrors ErrUnknownLifecycle.
var ErrUnknownDoc = errors.New("sdlccontract: unknown doc topic")

// Docs returns the canonical shared SDLC doc topics (name + description) in
// deterministic order. The returned slice is a copy; callers may modify it
// safely.
func Docs() []Doc {
	out := make([]Doc, len(sdlcDocs))
	copy(out, sdlcDocs)
	return out
}

// DocNames returns the canonical shared SDLC doc topic names in deterministic
// alphabetical order. The returned slice is a copy; callers may modify it
// safely.
func DocNames() []string {
	out := make([]string, len(sdlcDocs))
	for i, d := range sdlcDocs {
		out[i] = d.Name
	}
	sort.Strings(out)
	return out
}

// ReadDoc returns the raw markdown bytes for the named SDLC doc topic. Valid
// names are those returned by DocNames(). Returns ErrUnknownDoc for names not
// in that set; the markdown files themselves are guaranteed to exist by
// package tests.
func ReadDoc(name string) ([]byte, error) {
	if _, ok := docNameSet[name]; !ok {
		return nil, fmt.Errorf("%w: %q (valid: %s)", ErrUnknownDoc, name, strings.Join(DocNames(), ", "))
	}
	data, err := docsFS.ReadFile("docs/" + name + ".md")
	if err != nil {
		// Unreachable in a well-formed module — the package test verifies
		// every name in DocNames() resolves to a real embedded file. Surface
		// as a wrapped error rather than panic so a hand-edited build still
		// gets an actionable diagnostic.
		return nil, fmt.Errorf("sdlccontract: read embedded doc %q: %w", name, err)
	}
	return data, nil
}

// DocsFS returns the embedded docs filesystem as a concrete embed.FS. Files
// live under "docs/" (e.g. "docs/release-planning.md"). The concrete type lets
// host callers pass it straight to the docs registry
// (docs.RegisterPluginTopicsFor, which requires an embed.FS). The returned FS
// is read-only and safe to share across goroutines.
func DocsFS() embed.FS {
	return docsFS
}
