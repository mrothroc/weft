package docs

// Topic describes a documentation topic.
type Topic struct {
	Name        string
	Description string
}

// coreTopics are the platform-level topics embedded in core.
var coreTopics = []Topic{
	{"platform-overview", "Weft as a general-purpose orchestration platform: workflows, gates, executors, plugins"},
	{"custom-workflows", "Creating custom YAML workflow definitions with states, transitions, gates, and hints"},
	{"gate-authoring", "Defining quality gates: deterministic checks, stochastic endpoints, scoring, script gates"},
	{"executor-adapters", "Built-in executor adapters, the executor JSON protocol, and writing a custom adapter"},
	{"plugin-authoring", "Building weft plugins: manifest, bundle sections, stdio protocol, testing locally"},
	{"bundled-plugins", "How host-bundled plugins are materialized, cached, and ranked at lowest precedence (WEFT_BUNDLED_PLUGIN_CACHE, cache lifecycle)"},
	// Lives in core (not plugin) because the primer/session/gate schema is
	// universal across plugins; SDLC-specific examples live in the SDLC
	// plugin's design-documents.md.
	{"agent-workflow-gates", "Shipped design-before-implementation order, what each SDLC plugin actually enforces (and what it does not), and the not-yet-wired work-session provenance capability"},
	// Plugin environment contract + stdio transport protocol reference
	// (env vars, handshake, heartbeat, stderr capture, lifecycle invariants).
	{"plugin-environment-and-transport", "Plugin environment contract (WEFT_PROJECT_ROOT, WEFT_DB, WEFT_PLUGIN_CONFIG, WEFT_WORKSPACE, credential omission) and stdio transport protocol (handshake, plugin.ping heartbeat, stderr capture, lifecycle invariants)"},
	// The open, versioned data-interchange format (weft.interchange/v1)
	// behind weft export/import — lives in core because the format and the
	// export/import commands are domain-neutral (pkg/syncinterchange), not SDLC.
	{"interchange-format", "Open, versioned data-interchange format (weft.interchange/v1) behind weft export/import: envelope, source-ID remap-on-import, migrate/escape, and accounting for unsupported data"},
}
