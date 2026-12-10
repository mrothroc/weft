package weftlocal

import (
	"embed"

	"wefthq.dev/weft/internal/mcp/docs"
	_ "wefthq.dev/weft/plugins/weft-local/internal/runtimeinit"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// ManifestYAML holds the raw bytes of the weft-local plugin manifest.
//
//go:embed plugin.yaml
var ManifestYAML []byte

// PluginFS exposes the embedded weft-local manifest and bundle assets through
// a single filesystem so generic plugin discovery can load them uniformly.
//
//go:embed plugin.yaml workflows/*.yaml docs/*.md skills/*.md schemas/*.json
var PluginFS embed.FS

// DocsFS contains Markdown documentation topics bundled with weft-local.
//
//go:embed docs/*.md
var DocsFS embed.FS

// SkillsFS contains Markdown skill definitions bundled with weft-local.
//
//go:embed skills/*.md
var SkillsFS embed.FS

// BundledTopic is a documentation topic bundled with weft-local. It is exported
// so the stdio bridge (pluginserver.RegisterDocsSkillsDaemonHandlers) can serve
// real topic bodies without duplicating this list.
type BundledTopic struct {
	Name        string
	Description string
}

// localTopics are the documentation topics whose markdown bodies ship in this
// plugin's own docs/ tree (DocsFS). The eight shared SDLC topics — the four
// planning topics (release-planning, design-documents, acceptance-criteria,
// dependency-management) and the four agent/lifecycle topics (task-lifecycle,
// agent-onboarding, agent-supervision, planning-workflow) — are NOT here: their
// bodies live in the shared sdlc-contract module (sdlccontract.DocsFS) so
// weft-local and the cloud plugin cannot drift. See BundledTopics.
//
// Every topic here ships a real docs/<name>.md body. The former
// mode-management entry was removed: it documented the retired
// basic/local/cloud deployment-mode concept (the `mode` config key is
// deprecated and ignored — see internal/config/mode_deprecation.go) and
// carried no body, so it only advertised a body-less, obsolete topic in
// `weft docs list`. Generic platform-authoring references may also live here
// when their runtime implementation is owned by weft-local (doc-currency).
var localTopics = []BundledTopic{
	{Name: "design-attestation", Description: "Record an independent design verdict with weft-local"},
	{Name: "doc-currency", Description: "Generated Markdown regions, registry contract, CLI verification, and transition-gate wiring"},
	{Name: "managed-completion-evidence", Description: "Submit managed completion evidence to weft-local gates"},
	{Name: "multi-executor", Description: "Executor capabilities, setup, escalation policies, and enqueue/run guidance"},
}

// BundledTopics is the canonical list of documentation topics the weft-local
// plugin surfaces. Both the in-process docs registry (init below) and the stdio
// bridge (pluginserver) read from this single source of truth. The shared SDLC
// topics come from sdlccontract.Docs() (name + description) so the shared module
// owns the only copy of both the body and the metadata; the rest are
// localTopics.
var BundledTopics = func() []BundledTopic {
	shared := sdlccontract.Docs()
	out := make([]BundledTopic, 0, len(shared)+len(localTopics))
	for _, d := range shared {
		out = append(out, BundledTopic{Name: d.Name, Description: d.Description})
	}
	out = append(out, localTopics...)
	return out
}()

func init() {
	// Shared SDLC topics: bodies + descriptions live in the shared sdlc-contract
	// module. Register them against sdlccontract.DocsFS so an in-process reader
	// resolves the same bytes the cloud plugin ships.
	shared := sdlccontract.Docs()
	sharedTopics := make([]docs.Topic, len(shared))
	sharedPaths := make([]string, len(shared))
	for i, d := range shared {
		sharedTopics[i] = docs.Topic{Name: d.Name, Description: d.Description}
		sharedPaths[i] = "docs/" + d.Name + ".md"
	}
	docs.RegisterPluginTopicsFor("weft-local", sharedTopics, sdlccontract.DocsFS(), sharedPaths)

	// Local topics: bodies ship in this plugin's DocsFS.
	localDocsTopics := make([]docs.Topic, len(localTopics))
	localPaths := make([]string, len(localTopics))
	for i, t := range localTopics {
		localDocsTopics[i] = docs.Topic{Name: t.Name, Description: t.Description}
		localPaths[i] = "docs/" + t.Name + ".md"
	}
	docs.RegisterPluginTopicsFor("weft-local", localDocsTopics, DocsFS, localPaths)

	// NOTE: bundled-workflow lifecycle validation (including
	// software-engineering against the generated plugin-model task statuses)
	// is performed explicitly at plugin startup via
	// workflows.ValidateBundledWorkflows. This package no longer duplicates
	// that validation — see plugins/weft-local/workflows/embed.go.
}
