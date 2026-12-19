package plugin

import (
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/config"
)

var namePattern = regexp.MustCompile(`^[a-z0-9-]+$`)

// Manifest represents a parsed plugin.yaml file.
type Manifest struct {
	Name         string       `yaml:"name"`
	Version      string       `yaml:"version"`
	Description  string       `yaml:"description"`
	Author       string       `yaml:"author"`
	License      string       `yaml:"license"`
	Transport    string       `yaml:"transport"`
	Binary       string       `yaml:"binary"`
	Endpoint     string       `yaml:"endpoint"`
	Auth         *AuthConfig  `yaml:"auth"`
	Credentials  []Credential `yaml:"credentials"`
	Dependencies []Dependency `yaml:"dependencies"`
	Components   ComponentMap `yaml:"components"`
	Bundle       *Bundle      `yaml:"bundle,omitempty"`
	// Hooks are declarative lifecycle NOTICES (printed, never executed).
	Hooks *Hooks `yaml:"hooks,omitempty" json:"hooks,omitempty"`

	// ConsumesCredentials gates whether the loader passes operator auth
	// credentials (WEFT_API_TOKEN, WEFT_AUTH_TOKEN, WEFT_REFRESH_TOKEN,
	// WEFT_API_KEY, WEFT_TENANT_ID) into the plugin's process environment.
	// Default (false / not declared) means the loader explicitly removes
	// those keys from the inherited environment, enforcing least privilege.
	// Plugins that legitimately need to call a remote backend on the operator's
	// behalf (e.g., a cloud storage plugin) must set this to true.
	ConsumesCredentials bool `yaml:"consumes_credentials,omitempty" json:"consumes_credentials,omitempty"`

	// ConsumesLocalStore declares that this storage provider uses a local,
	// on-disk backing file whose existence the host can check before a read.
	// Default (false / not declared) means the host treats the provider as
	// not locally backed: default-path reads skip the file absence guard, but
	// explicit --db/WEFT_DB selection is refused for provider-storage commands.
	// Providers honoring that selection must opt in.
	ConsumesLocalStore bool `yaml:"consumes_local_store,omitempty" json:"consumes_local_store,omitempty"`

	// ConsumesLoginName opts a stdio plugin into nonempty host USER and LOGNAME values.
	ConsumesLoginName bool `yaml:"consumes_login_name,omitempty" json:"consumes_login_name,omitempty"`

	// ConfigKeys declares operator-settable config keys this plugin contributes.
	// A declared key is accepted by `weft config set`, merged per-key across the
	// project/user tiers exactly like a host key, and its resolved value is
	// forwarded into the plugin ConfigSnapshot. Core reads these declarations as
	// data — it never names a specific key — so the mechanism stays domain-neutral.
	ConfigKeys []ConfigKeyDecl `yaml:"config_keys,omitempty" json:"config_keys,omitempty"`
}

// ConfigKeyDecl declares one plugin-contributed config key. Type is one of
// "bool", "string", or "string_list" (the shapes the plugin ConfigSnapshot can
// carry). Name is a dotted lower-snake identifier and must not collide with a
// reserved host config key. A `default` is intentionally NOT part of the
// declaration: the plugin owns its own default in its own code, and the host
// never fabricates a value for an unset key (forwarding an unset key would
// reintroduce the "config that lies" defect this mechanism replaces).
type ConfigKeyDecl struct {
	Name        string `yaml:"name" json:"name"`
	Type        string `yaml:"type" json:"type"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// configKeyNamePattern is the accepted syntax for a plugin-contributed config
// key name: dotted segments of lower-snake identifiers (e.g.
// `acme.enabled`), matching the shape of the host's own keys.
var configKeyNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*$`)

// validateConfigKeys runs the shared structural checks for a manifest's
// config_keys block (both the YAML and JSON parsers use it so their rules
// cannot drift). It rejects an empty/malformed name, a type outside the
// supported set, a duplicate name within one manifest, and a name that collides
// with a reserved host config key (host keys are authoritative — a plugin may
// never shadow one).
func validateConfigKeys(prefix string, keys []ConfigKeyDecl) error {
	seen := make(map[string]bool, len(keys))
	for i, k := range keys {
		if k.Name == "" {
			return fmt.Errorf("%s: config_keys[%d].name is required", prefix, i)
		}
		if !configKeyNamePattern.MatchString(k.Name) {
			return fmt.Errorf("%s: config_keys[%d].name %q must match ^[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)*$", prefix, i, k.Name)
		}
		if config.KnownKey(k.Name) {
			return fmt.Errorf("%s: config_keys[%d].name %q collides with a reserved host config key", prefix, i, k.Name)
		}
		if reason, reserved := config.ReservedPluginKey(k.Name); reserved {
			return fmt.Errorf("%s: config_keys[%d].name %q is reserved and cannot be declared by a plugin: %s", prefix, i, k.Name, reason)
		}
		switch config.PluginKeyType(k.Type) {
		case config.PluginKeyBool, config.PluginKeyString, config.PluginKeyStringList:
		default:
			return fmt.Errorf("%s: config_keys[%d].type %q must be one of bool, string, string_list", prefix, i, k.Type)
		}
		if seen[k.Name] {
			return fmt.Errorf("%s: duplicate config key name %q", prefix, k.Name)
		}
		seen[k.Name] = true
	}
	return nil
}

// Bundle declares the assets a plugin contributes to the platform:
// workflows, gates, executors, documentation topics, skill fragments,
// and AI-client-facing assets (skills + slash commands) installable by
// `weft install` (this package only encodes the declarations).
// All paths are relative to the plugin's installation directory.
type Bundle struct {
	Workflows     []BundleWorkflow          `yaml:"workflows,omitempty" json:"workflows,omitempty"`
	Gates         []BundleGate              `yaml:"gates,omitempty" json:"gates,omitempty"`
	Executors     []BundleExecutor          `yaml:"executors,omitempty" json:"executors,omitempty"`
	Docs          []BundleDoc               `yaml:"docs,omitempty" json:"docs,omitempty"`
	Skills        []BundleSkill             `yaml:"skills,omitempty" json:"skills,omitempty"`
	SlashCommands []BundleSlashCommand      `yaml:"slash_commands,omitempty" json:"slash_commands,omitempty"`
	Tools         []BundleTool              `yaml:"tools,omitempty" json:"tools,omitempty"`
	Entities      []BundleEntity            `yaml:"entities,omitempty" json:"entities,omitempty"`
	Metadata      *PluginVocabularyMetadata `yaml:"metadata,omitempty" json:"metadata,omitempty"`
}

// PluginVocabularyMetadata declares the domain vocabulary a plugin contributes
// to the host surface. Core reads this metadata at startup to replace SDLC
// literals in provenance normalization, gate decoder resolution, degraded tool
// catalogs, and status guidance dispatch. Fields are optional — missing fields
// cause the host to use neutral fallbacks and log a warning.
type PluginVocabularyMetadata struct {
	// ProducerNames is the set of source/producer strings this plugin emits in
	// gate results. NormalizeSource matches these to set mode="local" and
	// trust="deterministic". Example: ["code_review", "code_review_async",
	// "plan_review", "plan_review_async", "design_review", "design_review_async"].
	ProducerNames []string `yaml:"producer_names,omitempty" json:"producer_names,omitempty"`

	// ReviewKinds maps a producer name substring to a review kind label.
	// Keys are lowercase substrings (e.g. "code", "design", "plan", "release").
	// Values are the kind label returned in SourceInfo.ReviewKind. When empty,
	// kindFrom falls back to its built-in substring match.
	ReviewKinds map[string]string `yaml:"review_kinds,omitempty" json:"review_kinds,omitempty"`

	// GateDecoderID is the plugin name string registered via
	// pluginruntime.RegisterGateResultDecoder. When non-empty, the worker gate
	// adapter resolves the decoder via this ID instead of a hard-coded literal.
	GateDecoderID string `yaml:"gate_decoder_id,omitempty" json:"gate_decoder_id,omitempty"`

	// DegradedToolNames lists the MCP tool names this plugin contributes to the
	// degraded (startup-error) tool catalog. When the host starts in degraded
	// mode, these names are added to the tool list alongside core-owned tools.
	DegradedToolNames []string `yaml:"degraded_tool_names,omitempty" json:"degraded_tool_names,omitempty"`

	// StatusGuidanceKind is a short token (e.g. "sdlc-release") that the host
	// uses to dispatch release-status guidance to the right registered provider.
	// When empty, the host emits a neutral status + name-only guidance.
	StatusGuidanceKind string `yaml:"status_guidance_kind,omitempty" json:"status_guidance_kind,omitempty"`

	// ServerInstructions is plugin-contributed text appended to the host's
	// neutral MCP server instructions. This is where a plugin names its own
	// tools and doc topics (e.g. weft-local's knowledge-search and
	// agent-supervision guidance) — the host's base instructions reference
	// only core-owned tools and must stay free of plugin vocabulary.
	ServerInstructions string `yaml:"server_instructions,omitempty" json:"server_instructions,omitempty"`

	// ActionCapabilities maps each tool action (in "tool.action" form, e.g.
	// "releases.create") to the capability string required to invoke it.
	// An empty string value means the action is always available (no gate).
	// The host merges this map with its core-owned set (auth/daemon/docs —
	// the tools the host itself implements) to derive the full
	// CapabilityGatingManifest at startup. Plugin-contributed tools (including
	// component-backed tools like quest) declare their actions here.
	//
	// Plugins that omit this field (or include it with no entries for a given
	// action) cause the host to default that action to always-available and
	// emit a one-time warning. This fallback preserves forward compatibility
	// when older plugin manifests encounter a newer host.
	ActionCapabilities map[string]string `yaml:"action_capabilities,omitempty" json:"action_capabilities,omitempty"`
}

// BundleEntity declares inventory metadata for a plugin-owned domain entity.
// Core validates and preserves these declarations but does not provision
// storage or CRUD handlers from them. The owning plugin remains responsible
// for its schema, migrations, indexes, and runtime operations.
type BundleEntity struct {
	Name    string                 `yaml:"name" json:"name"`
	Schema  map[string]interface{} `yaml:"schema,omitempty" json:"schema,omitempty"`   // JSON Schema for entity fields
	Indexes []string               `yaml:"indexes,omitempty" json:"indexes,omitempty"` // fields to index for queries
}

// BundleTool declares an MCP tool provided by the plugin.
// Core registers the tool dynamically and routes invocations to the plugin's
// tools component handler via the stdio protocol.
//
// Schema can be provided inline (Schema field) or as a separate JSON file
// (SchemaPath field, relative to plugin dir). If both are set, SchemaPath
// takes precedence. For simple tools, inline is convenient. For complex
// tools with many actions, a separate file enables IDE validation.
//
// A bundle tool's availability is governed purely by plugin source precedence
// (its owning plugin winning the relevant component). The legacy
// activate_when.mode deployment-mode gate was removed when deployment mode was
// retired; tool selection no longer consults any mode.
type BundleTool struct {
	Name        string                 `yaml:"name" json:"name"`
	Description string                 `yaml:"description" json:"description"`
	Schema      map[string]interface{} `yaml:"schema,omitempty" json:"schema,omitempty"`           // inline JSON Schema
	SchemaPath  string                 `yaml:"schema_path,omitempty" json:"schema_path,omitempty"` // path to JSON Schema file (relative to plugin dir)
	Timeout     string                 `yaml:"timeout,omitempty" json:"timeout,omitempty"`         // invocation timeout (e.g., "30s"), default 30s
	Component   string                 `yaml:"component,omitempty" json:"component,omitempty"`     // plugin component that handles invocations (default: "tools")
	// PositionalID names the schema property a CLI subcommand should bind a
	// single positional argument to (so `weft <tool> <action> <value>` works
	// without requiring the explicit `--<id-flag>`). Empty means "use the
	// canonical `id` property if the flattened schema declares it; otherwise
	// no positional pass-through". Plugins whose schemas use a domain-named
	// ID property (e.g. `experiment_id`, `pipeline_id`) declare it here so
	// the core proxy stays free of domain vocabulary. See
	// internal/cli/pluginproxy/command_builder.go::pickPositionalIDProperty.
	PositionalID string `yaml:"positional_id,omitempty" json:"positional_id,omitempty"`
}

// TargetComponent identifies the tool's effective dispatch component.
func (t BundleTool) TargetComponent() string {
	if t.Component == "" {
		return "tools"
	}
	return t.Component
}

// BundleWorkflow declares a workflow YAML provided by the plugin.
type BundleWorkflow struct {
	Name        string `yaml:"name" json:"name"`
	Path        string `yaml:"path" json:"path"` // relative to plugin dir
	Description string `yaml:"description" json:"description"`
}

// BundleGate declares a gate provided by the plugin.
type BundleGate struct {
	EvaluationTimeout        string                        `yaml:"evaluation_timeout,omitempty" json:"evaluation_timeout,omitempty"`
	ValidateEvaluationPolicy bool                          `yaml:"validate_evaluation_policy,omitempty" json:"validate_evaluation_policy,omitempty"`
	WorkerContext            *process.WorkerContextSupport `yaml:"worker_context,omitempty" json:"worker_context,omitempty"`
	EvidenceHelp             string                        `yaml:"evidence_help,omitempty" json:"evidence_help,omitempty"`
	Name                     string                        `yaml:"name" json:"name"`
	Type                     string                        `yaml:"type" json:"type"` // "deterministic", "stochastic", "script"
}

// BundleExecutor declares an executor adapter provided by the plugin.
type BundleExecutor struct {
	Name    string                 `yaml:"name" json:"name"`
	Adapter string                 `yaml:"adapter" json:"adapter"` // binary path relative to plugin dir
	Config  map[string]interface{} `yaml:"config,omitempty" json:"config,omitempty"`
}

// BundleDoc declares a documentation topic provided by the plugin.
type BundleDoc struct {
	Topic       string `yaml:"topic" json:"topic"`
	Path        string `yaml:"path" json:"path"` // markdown file relative to plugin dir
	Description string `yaml:"description" json:"description"`
}

// BundleSkill declares a skill asset provided by the plugin. Skills are
// markdown fragments that may be aggregated in-process (legacy use, see
// internal/app/app_bundles.go) and/or installed into AI-client skill
// directories by `weft install`.
//
// ID is the canonical plugin-scoped identity. Name is the legacy field;
// for backward compatibility callers MAY continue to set only Name.
// Parser normalization guarantees Name == ID after a successful
// ParseManifest / ParsePackageManifest, so existing consumers reading
// bs.Name keep working unchanged. New code should read bs.ID.
//
// Empty Priority (nil pointer) means "use default 50". Pointer typing
// is intentional so an explicit `priority: 0` is preserved verbatim.
//
// TargetClients lists AI clients (e.g. claude-code, cursor, codex) for
// which this skill is installed. Omit or use a nil/absent slice to mean
// "all clients". An explicit empty array (`target_clients: []`) is a
// validation error to prevent ambiguous "for nobody" declarations.
//
// ConflictPolicy defaults to "namespace". Valid values are
// "namespace" (prefixes the install_as filename with the plugin name on
// conflict), "error" (fail loudly), and "override" (replace).
//
// Overrides explicitly names plugin/asset pairs this skill replaces.
// Each entry must match `^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9-]*$`.
type BundleSkill struct {
	ID             string   `yaml:"id" json:"id"`
	Name           string   `yaml:"name,omitempty" json:"name,omitempty"`
	Path           string   `yaml:"path" json:"path"`
	Title          string   `yaml:"title,omitempty" json:"title,omitempty"`
	Description    string   `yaml:"description,omitempty" json:"description,omitempty"`
	TargetClients  []string `yaml:"target_clients,omitempty" json:"target_clients,omitempty"`
	Priority       *int     `yaml:"priority,omitempty" json:"priority,omitempty"`
	Tags           []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	InstallAs      string   `yaml:"install_as,omitempty" json:"install_as,omitempty"`
	ConflictPolicy string   `yaml:"conflict_policy,omitempty" json:"conflict_policy,omitempty"`
	Overrides      []string `yaml:"overrides,omitempty" json:"overrides,omitempty"`
}

// BundleSlashCommand declares a slash-command asset provided by the
// plugin and installable into AI-client command directories by
// `weft install`.
//
// ID is the plugin-scoped identity. Command is the user-visible token
// the AI client surfaces as `/<command>` (e.g. `/scaffold-workflow`).
// Both must match `^[a-z0-9][a-z0-9-]*$`.
//
// ConflictPolicy defaults to "error" — slash commands fail loudly on
// collision because two plugins responding to the same `/<command>`
// produce nondeterministic UX. Operators who want overlap must opt in
// via "namespace" or "override".
//
// All other fields share semantics with BundleSkill.
type BundleSlashCommand struct {
	ID             string   `yaml:"id" json:"id"`
	Path           string   `yaml:"path" json:"path"`
	Command        string   `yaml:"command" json:"command"`
	Title          string   `yaml:"title,omitempty" json:"title,omitempty"`
	Description    string   `yaml:"description,omitempty" json:"description,omitempty"`
	TargetClients  []string `yaml:"target_clients,omitempty" json:"target_clients,omitempty"`
	Priority       *int     `yaml:"priority,omitempty" json:"priority,omitempty"`
	Tags           []string `yaml:"tags,omitempty" json:"tags,omitempty"`
	ConflictPolicy string   `yaml:"conflict_policy,omitempty" json:"conflict_policy,omitempty"`
	Overrides      []string `yaml:"overrides,omitempty" json:"overrides,omitempty"`
}

// Credential declares a credential that a plugin requires or can use.
type Credential struct {
	Name        string `yaml:"name" json:"name"`               // Unique name, e.g. "api-token".
	Description string `yaml:"description" json:"description"` // Human-readable purpose.
	EnvVar      string `yaml:"env_var" json:"env_var"`         // Environment variable name.
	Required    bool   `yaml:"required" json:"required"`       // If true, plugin fails to start without it.
}

var envVarPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

type Component = coreplugin.Component
type ComponentMap = coreplugin.ComponentMap
type CapabilityDecl = coreplugin.CapabilityDecl

func NewComponentMap(m map[string]*Component) ComponentMap {
	return coreplugin.NewComponentMap(m)
}

// Dependency represents a required plugin dependency.
type Dependency struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
}

// EnabledComponents returns the names of enabled components.
func (m *Manifest) EnabledComponents() []string {
	return m.Components.EnabledNames()
}

// AllComponents returns every declared component in the manifest.
func (m *Manifest) AllComponents() []*Component {
	return m.Components.AllComponents()
}

// declaredReviewGateTypes is the component-local declaration reader shared by
// review ownership ranking and static inventory. It does not probe handlers.
func declaredReviewGateTypes(c *Component) (names []string, field string) {
	if c != nil {
		if len(c.HandlesGateTypes) > 0 {
			return appendGateTypes(nil, map[string]bool{}, c.HandlesGateTypes), "handles_gate_types"
		}
		if raw, ok := c.Config["types"]; ok {
			return appendGateTypes(nil, map[string]bool{}, legacyGateTypes(raw)), "config.types (legacy fallback)"
		}
	}
	return nil, "handles_gate_types"
}

// GateTypes returns the gate type names declared by any component.
func (m *Manifest) GateTypes() []string {
	seen := map[string]bool{}
	var all []string
	for _, component := range m.AllComponents() {
		all = appendGateTypes(all, seen, component.HandlesGateTypes)
	}
	if len(all) > 0 {
		return all
	}

	all = m.appendLegacyGateTypes(all, seen, "gates", m.Components.Get("gates"))
	all = m.appendLegacyGateTypes(all, seen, "review", m.Components.Get("review"))
	return all
}

func (m *Manifest) appendLegacyGateTypes(all []string, seen map[string]bool, componentName string, component *Component) []string {
	if component == nil || len(component.HandlesGateTypes) > 0 || component.Config == nil {
		return all
	}
	raw, ok := component.Config["types"]
	if !ok {
		return all
	}
	types := legacyGateTypes(raw)
	slog.Warn("plugin manifest uses deprecated gate type declaration",
		"deprecated_field", "components."+componentName+".config.types",
		"plugin_name", m.Name)
	return appendGateTypes(all, seen, types)
}

func appendGateTypes(all []string, seen map[string]bool, types []string) []string {
	for _, gateType := range types {
		if gateType == "" || seen[gateType] {
			continue
		}
		seen[gateType] = true
		all = append(all, gateType)
	}
	return all
}

func legacyGateTypes(raw interface{}) []string {
	switch items := raw.(type) {
	case []interface{}:
		types := make([]string, 0, len(items))
		for _, item := range items {
			if s, ok := item.(string); ok {
				types = append(types, s)
			}
		}
		return types
	case []string:
		return items
	default:
		return nil
	}
}

// ParseManifest parses plugin.yaml bytes into a Manifest and validates required fields.
func ParseManifest(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing plugin manifest: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

func (m *Manifest) validate() error {
	if m.Name == "" {
		return fmt.Errorf("plugin manifest: name is required")
	}
	if !namePattern.MatchString(m.Name) {
		return fmt.Errorf("plugin manifest: name %q must match pattern ^[a-z0-9-]+$", m.Name)
	}
	if m.Version == "" {
		return fmt.Errorf("plugin manifest: version is required")
	}
	if m.Transport == "" {
		return fmt.Errorf("plugin manifest: transport is required")
	}
	if m.Transport != "stdio" && m.Transport != "http" {
		return fmt.Errorf("plugin manifest: transport must be \"stdio\" or \"http\", got %q", m.Transport)
	}
	if m.Transport == "stdio" && m.Binary == "" {
		return fmt.Errorf("plugin manifest: binary is required for stdio transport")
	}
	if m.Transport == "http" && m.Endpoint == "" {
		return fmt.Errorf("plugin manifest: endpoint is required for http transport")
	}
	if m.Transport == "http" && m.Endpoint != "" {
		// Allow ${VAR} syntax (validated after env substitution).
		if !strings.Contains(m.Endpoint, "${") {
			if _, err := url.ParseRequestURI(m.Endpoint); err != nil {
				return fmt.Errorf("plugin manifest: endpoint %q is not a valid URI: %w", m.Endpoint, err)
			}
		}
	}
	if !m.Components.HasAny() && m.Bundle == nil {
		return fmt.Errorf("plugin manifest: at least one component or bundle must be declared")
	}
	if err := validateBundle("plugin manifest", m.Name, m.Bundle, m.Components); err != nil {
		return err
	}
	if err := validateHooks("plugin manifest", m.Hooks); err != nil {
		return err
	}
	if err := validateConfigKeys("plugin manifest", m.ConfigKeys); err != nil {
		return err
	}

	if err := coreplugin.ValidateDelegatedGateMethods(m.Components, m.Transport); err != nil {
		return err
	}
	if err := coreplugin.ValidatePlacementCapabilities(m.Components, m.Transport); err != nil {
		return err
	}
	// Validate credential declarations.
	seen := make(map[string]bool)
	for i, cred := range m.Credentials {
		if cred.Name == "" {
			return fmt.Errorf("plugin manifest: credentials[%d].name is required", i)
		}
		if cred.EnvVar == "" {
			return fmt.Errorf("plugin manifest: credentials[%d].env_var is required", i)
		}
		if !envVarPattern.MatchString(cred.EnvVar) {
			return fmt.Errorf("plugin manifest: credentials[%d].env_var %q must match ^[A-Z][A-Z0-9_]*$", i, cred.EnvVar)
		}
		if seen[cred.Name] {
			return fmt.Errorf("plugin manifest: duplicate credential name %q", cred.Name)
		}
		seen[cred.Name] = true
	}
	return nil
}

// --- Bundle validation (shared between Manifest and PackageManifest) ---

// identPattern is the canonical lower-kebab identifier syntax used for
// plugin-scoped IDs, slash-command names, install_as filenames, and AI
// client identifiers (claude-code, cursor, codex, ...).
var identPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// overrideRefPattern validates `plugin/asset` strings used in
// BundleSkill.Overrides and BundleSlashCommand.Overrides.
var overrideRefPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9-]*$`)

// validConflictPolicies is the closed set accepted on bundle.skills[]
// and bundle.slash_commands[]. The aggregation layer consumes these
// values; the manifest parser only validates that the wire payload is
// one of them.
var validConflictPolicies = map[string]struct{}{
	"namespace": {},
	"error":     {},
	"override":  {},
}

// canonicalClientHint is appended to target_clients validation errors so
// the error message gives the operator immediate next-steps.
const canonicalClientHint = "examples: claude-code, cursor, codex, gemini, opencode, pi"

// DefaultBundlePriority is the implicit priority used when a skill or
// slash command omits `priority`. Exposed so the aggregation layer can
// reuse the same constant without re-declaring it.
const DefaultBundlePriority = 50

// validateBundle runs all bundle-level structural checks for the YAML
// (`plugin manifest`) and JSON (`plugin.json`) parsers. Both parsers
// share the helper so error messages and rules cannot drift.
//
// pluginName is the manifest's `name` (already validated by the caller).
// It is used to detect self-overrides — a skill or slash command whose
// `overrides:` list names its own `<plugin>/<id>` pair, which is
// nonsense and must be rejected at parse time.
//
// validateBundle MUTATES Bundle in two intentional ways:
//   - For each BundleSkill, if ID is empty and Name is set, it copies
//     Name into ID (and vice versa). This keeps legacy callers reading
//     bs.Name working, while letting new code read bs.ID consistently.
//   - It does NOT default Priority. Callers that need defaulting should
//     fall back to DefaultBundlePriority when Priority is nil; storing
//     the default here would erase the "unset" signal the aggregation
//     layer may want.
func validateBundle(prefix, pluginName string, b *Bundle, components ComponentMap) error {
	if b == nil {
		return nil
	}
	seenGates := map[string]bool{}
	for _, g := range b.Gates {
		if seenGates[g.Name] {
			return fmt.Errorf("%s: duplicate bundle gate %q", prefix, g.Name)
		}
		seenGates[g.Name] = true
		if _, err := g.evaluationLimit(); err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
		if g.WorkerContext != nil {
			if g.Name == "" {
				return fmt.Errorf("%s: worker_context requires a gate name", prefix)
			}
			if err := g.WorkerContext.Validate(); err != nil {
				return fmt.Errorf("%s: gate %q: %w", prefix, g.Name, err)
			}
		}
	}
	for i, w := range b.Workflows {
		if w.Name == "" {
			return fmt.Errorf("%s: bundle.workflows[%d].name is required", prefix, i)
		}
		if w.Path == "" {
			return fmt.Errorf("%s: bundle.workflows[%d].path is required", prefix, i)
		}
	}
	for i, d := range b.Docs {
		if d.Topic == "" {
			return fmt.Errorf("%s: bundle.docs[%d].topic is required", prefix, i)
		}
		if d.Path == "" {
			return fmt.Errorf("%s: bundle.docs[%d].path is required", prefix, i)
		}
	}
	// Skills: per-entry validation, then intra-bundle uniqueness.
	skillIDs := make(map[string]int, len(b.Skills))
	for i := range b.Skills {
		s := &b.Skills[i]
		if err := normalizeAndValidateBundleSkill(prefix, pluginName, i, s); err != nil {
			return err
		}
		if prev, dup := skillIDs[s.ID]; dup {
			return fmt.Errorf("%s: bundle.skills[%d].id %q duplicates bundle.skills[%d]; ids must be unique within a single bundle", prefix, i, s.ID, prev)
		}
		skillIDs[s.ID] = i
	}
	// Slash commands: per-entry validation, then intra-bundle uniqueness
	// across both id and the user-visible command token. Two slash commands
	// with the same id OR the same command would race at install time.
	cmdIDs := make(map[string]int, len(b.SlashCommands))
	cmdTokens := make(map[string]int, len(b.SlashCommands))
	for i := range b.SlashCommands {
		c := &b.SlashCommands[i]
		if err := validateBundleSlashCommand(prefix, pluginName, i, c); err != nil {
			return err
		}
		if prev, dup := cmdIDs[c.ID]; dup {
			return fmt.Errorf("%s: bundle.slash_commands[%d].id %q duplicates bundle.slash_commands[%d]; ids must be unique within a single bundle", prefix, i, c.ID, prev)
		}
		cmdIDs[c.ID] = i
		if prev, dup := cmdTokens[c.Command]; dup {
			return fmt.Errorf("%s: bundle.slash_commands[%d].command %q duplicates bundle.slash_commands[%d]; command tokens must be unique within a single bundle", prefix, i, c.Command, prev)
		}
		cmdTokens[c.Command] = i
	}
	for i, t := range b.Tools {
		if component := components.Get(t.TargetComponent()); component != nil && component.ProtocolOnly {
			return fmt.Errorf("%s: bundle.tools[%d] %q targets protocol_only component %q", prefix, i, t.Name, t.TargetComponent())
		}
		if t.Name == "" {
			return fmt.Errorf("%s: bundle.tools[%d].name is required", prefix, i)
		}
		if t.Schema == nil && t.SchemaPath == "" {
			return fmt.Errorf("%s: bundle.tools[%d] requires schema or schema_path", prefix, i)
		}
	}
	for i, e := range b.Entities {
		if e.Name == "" {
			return fmt.Errorf("%s: bundle.entities[%d].name is required", prefix, i)
		}
	}
	return nil
}

// normalizeAndValidateBundleSkill resolves the id/name backward-compat
// aliasing rule and runs the new field-level validation. Mutates the
// skill in place to set the missing of {ID, Name} when only one is
// supplied so downstream consumers do not have to know about the
// legacy/canonical split.
//
// pluginName is the owning manifest's name; it is needed to detect
// self-overrides where a skill names its own `<plugin>/<id>` pair in
// `overrides:`.
func normalizeAndValidateBundleSkill(prefix, pluginName string, i int, s *BundleSkill) error {
	switch {
	case s.ID == "" && s.Name == "":
		return fmt.Errorf("%s: bundle.skills[%d].id is required (legacy field `name` also accepted)", prefix, i)
	case s.ID == "" && s.Name != "":
		s.ID = s.Name
	case s.ID != "" && s.Name == "":
		s.Name = s.ID
	case s.ID != s.Name:
		return fmt.Errorf("%s: bundle.skills[%d] has conflicting id %q and legacy name %q; set only one (or both equal)", prefix, i, s.ID, s.Name)
	}
	if !identPattern.MatchString(s.ID) {
		return fmt.Errorf("%s: bundle.skills[%d].id %q must match ^[a-z0-9][a-z0-9-]*$", prefix, i, s.ID)
	}
	if s.Path == "" {
		return fmt.Errorf("%s: bundle.skills[%d].path is required", prefix, i)
	}
	if err := validateTargetClients(prefix, fmt.Sprintf("bundle.skills[%d]", i), s.TargetClients); err != nil {
		return err
	}
	if err := validatePriority(prefix, fmt.Sprintf("bundle.skills[%d]", i), s.Priority); err != nil {
		return err
	}
	if err := validateConflictPolicy(prefix, fmt.Sprintf("bundle.skills[%d]", i), s.ConflictPolicy); err != nil {
		return err
	}
	if s.InstallAs != "" && !identPattern.MatchString(s.InstallAs) {
		return fmt.Errorf("%s: bundle.skills[%d].install_as %q must match ^[a-z0-9][a-z0-9-]*$", prefix, i, s.InstallAs)
	}
	if err := validateOverrides(prefix, fmt.Sprintf("bundle.skills[%d]", i), s.Overrides); err != nil {
		return err
	}
	if err := rejectSelfOverride(prefix, fmt.Sprintf("bundle.skills[%d]", i), pluginName, s.ID, s.Overrides); err != nil {
		return err
	}
	for ti, tag := range s.Tags {
		if tag == "" {
			return fmt.Errorf("%s: bundle.skills[%d].tags[%d] must not be empty", prefix, i, ti)
		}
	}
	return nil
}

// validateBundleSlashCommand runs all field-level validation for a
// single slash command declaration.
//
// Slash commands intentionally do NOT support `conflict_policy` values
// other than "error" (or empty, which defaults to error at aggregation).
// Two plugins responding to the same `/<command>` produce nondeterministic
// UX that no namespace or override scheme can safely resolve, so the wire
// format rejects the other policies up-front.
//
// pluginName is the owning manifest's name; used for self-override
// rejection.
func validateBundleSlashCommand(prefix, pluginName string, i int, c *BundleSlashCommand) error {
	if c.ID == "" {
		return fmt.Errorf("%s: bundle.slash_commands[%d].id is required", prefix, i)
	}
	if !identPattern.MatchString(c.ID) {
		return fmt.Errorf("%s: bundle.slash_commands[%d].id %q must match ^[a-z0-9][a-z0-9-]*$", prefix, i, c.ID)
	}
	if c.Path == "" {
		return fmt.Errorf("%s: bundle.slash_commands[%d].path is required", prefix, i)
	}
	if c.Command == "" {
		return fmt.Errorf("%s: bundle.slash_commands[%d].command is required", prefix, i)
	}
	if !identPattern.MatchString(c.Command) {
		return fmt.Errorf("%s: bundle.slash_commands[%d].command %q must match ^[a-z0-9][a-z0-9-]*$", prefix, i, c.Command)
	}
	if err := validateTargetClients(prefix, fmt.Sprintf("bundle.slash_commands[%d]", i), c.TargetClients); err != nil {
		return err
	}
	if err := validatePriority(prefix, fmt.Sprintf("bundle.slash_commands[%d]", i), c.Priority); err != nil {
		return err
	}
	if err := validateSlashCommandConflictPolicy(prefix, fmt.Sprintf("bundle.slash_commands[%d]", i), c.ConflictPolicy); err != nil {
		return err
	}
	if err := validateOverrides(prefix, fmt.Sprintf("bundle.slash_commands[%d]", i), c.Overrides); err != nil {
		return err
	}
	if err := rejectSelfOverride(prefix, fmt.Sprintf("bundle.slash_commands[%d]", i), pluginName, c.ID, c.Overrides); err != nil {
		return err
	}
	for ti, tag := range c.Tags {
		if tag == "" {
			return fmt.Errorf("%s: bundle.slash_commands[%d].tags[%d] must not be empty", prefix, i, ti)
		}
	}
	return nil
}

// validateSlashCommandConflictPolicy enforces the slash-command-only rule
// that the policy may be empty (which defaults to "error" at aggregation)
// or explicitly "error". "namespace" and "override" are rejected because
// they have no safe semantic for user-visible commands.
func validateSlashCommandConflictPolicy(prefix, fieldPath, policy string) error {
	switch policy {
	case "", "error":
		return nil
	case "namespace", "override":
		return fmt.Errorf("%s: %s.conflict_policy %q is not supported on slash commands; only \"error\" (or empty, which defaults to error) is allowed because two plugins responding to the same /<command> produce nondeterministic UX", prefix, fieldPath, policy)
	default:
		return fmt.Errorf("%s: %s.conflict_policy %q must be \"error\" (or empty)", prefix, fieldPath, policy)
	}
}

// rejectSelfOverride fails when the asset's overrides[] names its own
// `<pluginName>/<assetID>` pair. Self-override is nonsense — a plugin
// cannot override an asset that does not yet exist (its own asset is
// what it is contributing).
func rejectSelfOverride(prefix, fieldPath, pluginName, assetID string, overrides []string) error {
	if pluginName == "" || assetID == "" {
		return nil
	}
	self := pluginName + "/" + assetID
	for i, ref := range overrides {
		if ref == self {
			return fmt.Errorf("%s: %s.overrides[%d] %q references the declaring asset itself; self-overrides are not permitted", prefix, fieldPath, i, ref)
		}
	}
	return nil
}

// validateTargetClients checks the optional client-identifier slice. A
// missing/nil slice means "all clients". An explicitly empty slice on
// the wire is rejected because it produces an unambiguously
// no-op declaration that is almost certainly a bug.
func validateTargetClients(prefix, fieldPath string, clients []string) error {
	if clients == nil {
		return nil
	}
	if len(clients) == 0 {
		return fmt.Errorf("%s: %s.target_clients must not be empty (omit the field for \"all clients\"; %s)", prefix, fieldPath, canonicalClientHint)
	}
	for i, c := range clients {
		if !identPattern.MatchString(c) {
			return fmt.Errorf("%s: %s.target_clients[%d] %q must be a non-empty client identifier matching ^[a-z0-9][a-z0-9-]*$ (%s)", prefix, fieldPath, i, c, canonicalClientHint)
		}
	}
	return nil
}

// validatePriority enforces the 0..100 range. nil is a valid sentinel
// for "use default 50" and is intentionally not mutated here.
func validatePriority(prefix, fieldPath string, p *int) error {
	if p == nil {
		return nil
	}
	if *p < 0 || *p > 100 {
		return fmt.Errorf("%s: %s.priority %d out of range [0,100]", prefix, fieldPath, *p)
	}
	return nil
}

// validateConflictPolicy accepts the empty string (parser applies
// the per-section default) or a value in the closed enum.
func validateConflictPolicy(prefix, fieldPath, policy string) error {
	if policy == "" {
		return nil
	}
	if _, ok := validConflictPolicies[policy]; !ok {
		return fmt.Errorf("%s: %s.conflict_policy %q must be one of [namespace, error, override]", prefix, fieldPath, policy)
	}
	return nil
}

// validateOverrides ensures every override reference is a well-formed
// `plugin/asset` pair.
func validateOverrides(prefix, fieldPath string, overrides []string) error {
	for i, ref := range overrides {
		if !overrideRefPattern.MatchString(ref) {
			return fmt.Errorf("%s: %s.overrides[%d] %q must match ^[a-z0-9][a-z0-9-]*\\/[a-z0-9][a-z0-9-]*$ (form: \"<plugin>/<asset-id>\")", prefix, fieldPath, i, ref)
		}
	}
	return nil
}

// validateHooks checks the declarative lifecycle notices. Each present hook
// must carry a non-empty message and, if a docs_url is given, a syntactically
// valid absolute URL. A hook is a NOTICE — it has no executable content — so a
// manifest carrying the legacy {command} shape deserializes into a Hook with an
// empty Message and is rejected here, which is the parse-time guard that keeps
// the old arbitrary-code-execution shape from riding in.
func validateHooks(prefix string, h *Hooks) error {
	if h == nil {
		return nil
	}
	for _, hk := range []struct {
		name string
		hook *Hook
	}{
		{"post_install", h.PostInstall},
		{"pre_uninstall", h.PreUninstall},
		{"post_update", h.PostUpdate},
	} {
		if hk.hook == nil {
			continue
		}
		if strings.TrimSpace(hk.hook.Message) == "" {
			return fmt.Errorf("%s: hooks.%s.message is required and must be non-empty (hooks are declarative notices, not commands)", prefix, hk.name)
		}
		if hk.hook.DocsURL != "" {
			if u, err := url.ParseRequestURI(hk.hook.DocsURL); err != nil || u.Scheme == "" || u.Host == "" {
				return fmt.Errorf("%s: hooks.%s.docs_url %q is not a valid absolute URL", prefix, hk.name, hk.hook.DocsURL)
			}
		}
	}
	return nil
}
