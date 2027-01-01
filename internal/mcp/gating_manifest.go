package mcp

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/plugin"
)

// Deprecated: CheckGate is a no-op retained for backward compatibility.
// Runtime gating is now handled by capability-based tool visibility filtering
// (ToolsForCapabilities / FilteredDefinitionByCapabilities). Individual tool
// handlers still call CheckGate but it always returns nil. These call sites
// will be removed in a follow-up task.
func CheckGate(_ string) error {
	return nil
}

// CapGateEntry declares the capability required for a tool action.
// An empty RequiredCapability means the action is always available (local, no gate).
type CapGateEntry struct {
	RequiredCapability string // Empty = always available (Mode 1+).
	ErrorMessage       string
}

// capLocal is a CapGateEntry that allows any mode (no capability required).
var capLocal = CapGateEntry{}

// capRequire returns a CapGateEntry requiring the given capability.
func capRequire(capName, msg string) CapGateEntry {
	return CapGateEntry{RequiredCapability: capName, ErrorMessage: msg}
}

// capabilityGatingManifestMu guards the cached manifest and the once flag.
// The cache is intentionally not a sync.Once so that InitCapabilityGatingManifest
// can seed it exactly once from plugin vocabulary before the server starts.
// After the first seeded call (or first lazy-init call if Init was never called),
// the manifest is immutable: all callers treat it as read-only.
var (
	capabilityGatingManifestMu    sync.RWMutex
	capabilityGatingManifestCache map[string]CapGateEntry
	capabilityGatingManifestReady bool
	capabilityVocabularyMissing   bool
)

// InitCapabilityGatingManifest seeds the capability gating manifest from the
// active plugin's declared action capabilities. It must be called once, before
// the first CapabilityGatingManifest() call, typically in MCP server startup.
// Calling it after the manifest has already been built is a no-op (the first
// call wins — safe if multiple code paths race to initialise).
//
// Nil vocabulary selects the existing core-owned manifest. Core tools and
// taskless dispatch must work without a bundled or installed domain plugin.
// Non-nil plugin declarations retain their existing capability requirements.
func InitCapabilityGatingManifest(vocab *plugin.PluginVocabularyMetadata) {

	capabilityGatingManifestMu.Lock()
	defer capabilityGatingManifestMu.Unlock()
	if capabilityGatingManifestReady {
		return
	}
	capabilityVocabularyMissing = vocab == nil
	if capabilityVocabularyMissing {
		slog.Warn("plugin vocabulary unavailable", "missing_capability", "plugin_vocabulary", "metadata", "bundle.metadata.action_capabilities")
	}
	capabilityGatingManifestCache = buildCapabilityGatingManifest(vocab)
	capabilityGatingManifestReady = true
}

// CapabilityGatingManifest returns the complete manifest of all tool actions
// and their required capabilities. Every MCP tool action must have an entry.
//
// Capability names:
//   - "" (empty) = always available (local, no gate needed)
//   - "review:code" = requires code review capability
//   - "knowledge:cloud" = requires cloud knowledge storage
//
// The returned map is shared across callers and MUST be treated as read-only.
// Call InitCapabilityGatingManifest before the first call to seed plugin-
// declared capabilities; otherwise the manifest is built from core-owned
// entries only (safe fallback, appropriate for tests).
func CapabilityGatingManifest() map[string]CapGateEntry {
	capabilityGatingManifestMu.RLock()
	if capabilityGatingManifestReady {
		m := capabilityGatingManifestCache
		capabilityGatingManifestMu.RUnlock()
		return m
	}
	capabilityGatingManifestMu.RUnlock()

	// Lazy admission must have the same missing-vocabulary posture and
	// one-time diagnostic as explicit startup initialization.
	InitCapabilityGatingManifest(nil)
	capabilityGatingManifestMu.RLock()
	defer capabilityGatingManifestMu.RUnlock()
	return capabilityGatingManifestCache
}

// BuildCapabilityGatingManifest constructs the capability gating manifest by
// merging the core-owned tool actions with the plugin's declared action
// capabilities. This is the exported builder used by tests that need to
// inspect a specific vocabulary without affecting the global cache.
func BuildCapabilityGatingManifest(vocab *plugin.PluginVocabularyMetadata) map[string]CapGateEntry {
	return buildCapabilityGatingManifest(vocab)
}

// buildCapabilityGatingManifest is the internal builder. It merges:
//  1. Core-owned tool actions (auth, daemon, docs) — hardcoded here because
//     these tools are implemented by the host itself regardless of plugin.
//  2. Plugin-declared action capabilities from vocab.ActionCapabilities (if present).
//     Each entry maps "tool.action" → capability string (empty = always available).
//
// When vocab is nil or vocab.ActionCapabilities is empty, all actions not in
// the core set default to always-available and a single warning is logged.
// This fallback ensures forward compatibility when an older plugin manifest
// (lacking action_capabilities) connects to a newer host.
func buildCapabilityGatingManifest(vocab *plugin.PluginVocabularyMetadata) map[string]CapGateEntry {
	// Core-owned entries: tools that the host always provides,
	// independent of any plugin. These must never be removed from
	// this map — they are the host's own tool surface.
	m := map[string]CapGateEntry{
		// auth — always available (login itself must work without auth)
		"auth.login":   capLocal,
		"auth.logout":  capLocal,
		"auth.status":  capLocal,
		"auth.refresh": capLocal,

		// daemon — core-owned ingress
		"daemon.enqueue": capLocal,

		// daemon — always available
		"daemon.scale":            capLocal,
		"daemon.workers":          capLocal,
		"daemon.status":           capLocal,
		"daemon.costs":            capLocal,
		"daemon.models":           capLocal,
		"daemon.list_escalations": capLocal,
		"daemon.redispatch":       capLocal,
		"daemon.worker_liveness":  capLocal,

		// engines — host-owned engine performance observations
		"engines.scorecard": capLocal,

		// docs — always available
		"docs.list": capLocal,
		"docs.get":  capLocal,

		// config — host-owned configuration; always available
		"config.list":          capLocal,
		"config.get":           capLocal,
		"config.set":           capLocal,
		"config.unset":         capLocal,
		"config.reload_plugin": capLocal,

		// worker — host-owned observations; always available. Worker
		// lifecycle (start/stop) is intentionally NOT an MCP action (design §5).
		"worker.list":        capLocal,
		"worker.liveness":    capLocal,
		"worker.escalations": capLocal,
	}

	if vocab == nil {
		return m
	}
	if len(vocab.ActionCapabilities) == 0 {
		slog.Warn("plugin vocabulary declares no action_capabilities; all plugin-contributed tool actions default to always-available (fallback for older manifests)")
		return m
	}

	for action, capName := range vocab.ActionCapabilities {
		if capName == "" {
			m[action] = capLocal
		} else {
			m[action] = capRequire(capName, capName)
		}
	}

	return m
}

// CheckGateWithRegistry verifies that the given tool.action is allowed based on
// the capabilities registered in the provided registry.
// Returns nil if the action is allowed (no capability required or capability present),
// or an error describing the missing capability.
// Unknown actions default to allowed (no gate) to preserve the open-source
// Mode 1 experience, but a warning is logged to surface missing manifest entries.
func CheckGateWithRegistry(tool Tool, action string, reg *capability.Registry) error {
	toolAction := tool.Definition().Name + "." + action
	// A core-owned tool is gated only by the core manifest: plugin vocabulary
	// never applies and missing vocabulary never refuses it.
	if coreOwnedTool(tool) {
		return checkCoreGate(toolAction, reg)
	}
	manifest := CapabilityGatingManifest()
	if vocabularyMissingNow() {
		return plugin.MissingCapability("plugin_vocabulary", "plugin action requires bundle.metadata.action_capabilities vocabulary")
	}
	return CheckGateWithRegistryFromManifest(toolAction, reg, manifest)
}

// CheckGateWithRegistryFromManifest is the underlying implementation for
// CheckGateWithRegistry. It accepts an explicit manifest map so callers that
// already hold a built manifest (e.g., tests using BuildCapabilityGatingManifest)
// can skip the process-level cache lookup.
func CheckGateWithRegistryFromManifest(toolAction string, reg *capability.Registry, manifest map[string]CapGateEntry) error {
	entry, ok := manifest[toolAction]
	if !ok {
		slog.Warn("tool action not in capability gating manifest, defaulting to allowed", "action", toolAction)
		return nil
	}
	if entry.RequiredCapability == "" {
		return nil
	}
	if reg.Has(entry.RequiredCapability) {
		return nil
	}
	if entry.ErrorMessage != "" {
		return fmt.Errorf("%s requires the %q capability — install a plugin that provides it", entry.ErrorMessage, entry.RequiredCapability)
	}
	return fmt.Errorf("action requires the %q capability — install a plugin that provides it", entry.RequiredCapability)
}

// ToolsForCapabilities returns the subset of tools that should be visible based
// on the capabilities registered in the provided registry.
// A tool is visible if at least one of its actions requires no capability or
// has its required capability registered. Tools not found in the manifest are
// included (safe default for unknown tools).
func ToolsForCapabilities(allTools []Tool, reg *capability.Registry) []Tool {
	manifest := CapabilityGatingManifest()
	missing := vocabularyMissingNow()

	var visible []Tool
	for _, tool := range allTools {
		if toolVisibleWithCapabilities(tool, manifest, reg, missing) {
			visible = append(visible, tool)
		}
	}
	return visible
}

// vocabularyMissingNow reads the vocabulary-missing flag under the manifest lock.
func vocabularyMissingNow() bool {
	capabilityGatingManifestMu.RLock()
	defer capabilityGatingManifestMu.RUnlock()
	return capabilityVocabularyMissing
}

// toolVisibleWithCapabilities returns true if at least one action for the tool
// is available. A core-owned tool answers to the core manifest alone; any other
// tool to the plugin-derived manifest. A tool with no manifest entries at all
// defaults to visible.
func toolVisibleWithCapabilities(t Tool, manifest map[string]CapGateEntry, reg *capability.Registry, missing bool) bool {
	toolName := t.Definition().Name
	coreOwned := coreOwnedTool(t)
	if missing && !coreOwned {
		return false
	}
	found := false
	prefix := toolName + "."
	for action := range manifest {
		if strings.HasPrefix(action, prefix) {
			found = true
			if actionAvailableForTool(toolName, strings.TrimPrefix(action, prefix), manifest, reg, coreOwned, missing) {
				return true
			}
		}
	}
	return !found
}

// actionAvailableForTool is the ONE availability rule shared by visibility and
// enum filtering: a core-owned tool answers to the core manifest alone, every
// other tool to the plugin-derived manifest. The advertised set therefore
// equals the callable set.
func actionAvailableForTool(toolName, action string, manifest map[string]CapGateEntry, reg *capability.Registry, coreOwned, missing bool) bool {
	if coreOwned {
		return checkCoreGate(toolName+"."+action, reg) == nil
	}
	if missing {
		return false
	}
	entry, ok := manifest[toolName+"."+action]
	if !ok {
		return true
	}
	return entry.RequiredCapability == "" || reg.Has(entry.RequiredCapability)
}

// FilteredDefinitionByCapabilities returns a copy of the tool's Definition with
// the action enum filtered to only include actions whose required capabilities
// are registered (or that require no capability).
// If the tool has no "action" property or no "enum" key, the definition is
// returned unchanged.
//
// Tools may emit their schema either via the structured ToolInputSchema
// (mcp-go's WithString/WithNumber builders) or via RawInputSchema (used by
// PluginProxyTool to keep schema metadata intact). This filter handles both
// shapes.
func FilteredDefinitionByCapabilities(t Tool, reg *capability.Registry) gomcp.Tool {
	def := t.Definition()
	manifest := CapabilityGatingManifest()
	missing := vocabularyMissingNow()
	toolName := def.Name
	coreOwned := coreOwnedTool(t)

	if len(def.RawInputSchema) > 0 {
		filtered, ok := filteredRawInputSchema(def.RawInputSchema, toolName, manifest, reg, coreOwned, missing)
		if ok {
			def.RawInputSchema = filtered
		}
		return def
	}

	actionProp, ok := def.InputSchema.Properties["action"]
	if !ok {
		return def
	}
	actionMap, ok := actionProp.(map[string]interface{})
	if !ok {
		return def
	}
	enumRaw, ok := actionMap["enum"]
	if !ok {
		return def
	}

	actions, ok := actionEnumStrings(enumRaw)
	if !ok {
		return def
	}

	filtered := filterActionsByCapability(actions, toolName, manifest, reg, coreOwned, missing)

	// Build a new action map to avoid mutating the original.
	newActionMap := make(map[string]interface{}, len(actionMap))
	for k, v := range actionMap {
		newActionMap[k] = v
	}
	newActionMap["enum"] = filtered

	// Build new properties map.
	newProps := make(map[string]any, len(def.InputSchema.Properties))
	for k, v := range def.InputSchema.Properties {
		newProps[k] = v
	}
	newProps["action"] = newActionMap

	def.InputSchema.Properties = newProps
	return def
}

// actionEnumStrings normalizes a JSON-Schema enum value to a []string slice.
// Enums declared via mcp-go's Enum() arrive as []string, but values that have
// been round-tripped through json.Marshal/Unmarshal become []interface{}.
// Returns ok=false when the value is neither shape.
func actionEnumStrings(enumRaw any) ([]string, bool) {
	switch e := enumRaw.(type) {
	case []string:
		return e, true
	case []interface{}:
		out := make([]string, 0, len(e))
		for _, v := range e {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

// filterActionsByCapability returns the subset of actions that are available
// for this tool (see actionAvailableForTool). Unknown actions are kept by
// default to preserve forward compatibility with plugins that declare actions
// before the manifest catches up.
func filterActionsByCapability(actions []string, toolName string, manifest map[string]CapGateEntry, reg *capability.Registry, coreOwned, missing bool) []string {
	out := make([]string, 0, len(actions))
	for _, actionName := range actions {
		if actionAvailableForTool(toolName, actionName, manifest, reg, coreOwned, missing) {
			out = append(out, actionName)
		}
	}
	return out
}

// filteredRawInputSchema parses a raw JSON schema, strips top-level
// oneOf/allOf/anyOf combinators, filters its top-level action enum by
// capability when present, and returns the re-marshaled schema. The input bytes
// are not mutated. Returns ok=false only when the schema can't be parsed or
// there is nothing to change.
func filteredRawInputSchema(raw []byte, toolName string, manifest map[string]CapGateEntry, reg *capability.Registry, coreOwned, missing bool) ([]byte, bool) {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, false
	}

	hadCombinators := hasTopLevelSchemaCombinators(schema)
	newSchema := make(map[string]any, len(schema))
	for k, v := range schema {
		newSchema[k] = v
	}
	stripTopLevelSchemaCombinators(newSchema)

	props, ok := schema["properties"].(map[string]any)
	if !ok {
		if !hadCombinators {
			return nil, false
		}
		return marshalFilteredSchema(newSchema)
	}
	actionProp, ok := props["action"].(map[string]any)
	if !ok {
		if !hadCombinators {
			return nil, false
		}
		return marshalFilteredSchema(newSchema)
	}
	enumRaw, ok := actionProp["enum"]
	if !ok {
		if !hadCombinators {
			return nil, false
		}
		return marshalFilteredSchema(newSchema)
	}

	actions, ok := actionEnumStrings(enumRaw)
	if !ok {
		if !hadCombinators {
			return nil, false
		}
		return marshalFilteredSchema(newSchema)
	}

	filtered := filterActionsByCapability(actions, toolName, manifest, reg, coreOwned, missing)

	// Mutate copies; never touch the original maps.
	newActionProp := make(map[string]any, len(actionProp))
	for k, v := range actionProp {
		newActionProp[k] = v
	}
	newActionProp["enum"] = filtered

	newProps := make(map[string]any, len(props))
	for k, v := range props {
		newProps[k] = v
	}
	newProps["action"] = newActionProp

	newSchema["properties"] = newProps

	return marshalFilteredSchema(newSchema)
}

func hasTopLevelSchemaCombinators(schema map[string]any) bool {
	if _, ok := schema["oneOf"]; ok {
		return true
	}
	if _, ok := schema["allOf"]; ok {
		return true
	}
	_, ok := schema["anyOf"]
	return ok
}

func marshalFilteredSchema(schema map[string]any) ([]byte, bool) {
	out, err := json.Marshal(schema)
	if err != nil {
		return nil, false
	}
	return out, true
}

// ValidatePluginVocabulary replaces the former panic with a startup error when
// plugin-contributed tools require metadata. Core-only hosts may omit it.
func ValidatePluginVocabulary(vocab *plugin.PluginVocabularyMetadata, required bool) error {
	if required && vocab == nil {
		return plugin.MissingCapability("plugin_vocabulary", "plugin tools require bundle.metadata.action_capabilities vocabulary at startup")
	}
	return nil
}

// Core declarations are immutable host code, independent of plugin vocabulary
// and its reloads. Build the membership index once; no invalidation is needed.
var coreGatingManifest = buildCapabilityGatingManifest(nil)

var coreManifestToolNames = func() map[string]struct{} {
	names := make(map[string]struct{})
	for key := range coreGatingManifest {
		name, _, _ := strings.Cut(key, ".")
		names[name] = struct{}{}
	}
	return names
}()

// coreOwnedTool reports whether a tool is host-owned: a native host tool named
// in the core manifest, or a proxy selected by the core source rank. The quest
// mirror decorator delegates to its inner tool.
func coreOwnedTool(t Tool) bool {
	switch tool := t.(type) {
	case *PluginProxyTool:
		return tool.coreOwned
	case *QuestMirrorTool:
		return coreOwnedTool(tool.inner)
	}
	_, ok := coreManifestToolNames[t.Definition().Name]
	return ok
}

// pluginProvidedTool reports whether a tool is contributed by a plugin: a
// non-core PluginProxyTool, seen through the quest mirror decorator.
func pluginProvidedTool(t Tool) bool {
	switch tool := t.(type) {
	case *PluginProxyTool:
		return !tool.coreOwned
	case *QuestMirrorTool:
		return pluginProvidedTool(tool.inner)
	}
	return false
}

// checkCoreGate gates a core-owned tool action by the core manifest alone.
// Plugin vocabulary never applies, and an action with no core entry is allowed
// (core tools validate their own actions).
func checkCoreGate(toolAction string, reg *capability.Registry) error {
	entry, ok := coreGatingManifest[toolAction]
	if !ok || entry.RequiredCapability == "" {
		return nil
	}
	if reg.Has(entry.RequiredCapability) {
		return nil
	}
	if entry.ErrorMessage != "" {
		return fmt.Errorf("%s requires the %q capability — install a plugin that provides it", entry.ErrorMessage, entry.RequiredCapability)
	}
	return fmt.Errorf("action requires the %q capability — install a plugin that provides it", entry.RequiredCapability)
}
