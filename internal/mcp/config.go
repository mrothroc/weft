package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// PluginReloadResult is the host-shaped result of a single-plugin reload.
// The MCP layer keeps its own struct rather than importing internal/plugin so
// the config tool stays free of plugin-runtime coupling.
type PluginReloadResult struct {
	Plugin                string   `json:"plugin"`
	NewVersion            string   `json:"new_version"`
	PreviouslyActiveComps []string `json:"previously_active_components"`
	ReactivatedComps      []string `json:"reactivated_components"`
}

// PluginReloader is the host hook that the config tool calls when an operator
// asks for `action=reload_plugin`. Injected by the host so the config tool
// can stay decoupled from the plugin runtime; nil means the action is not
// supported in this build of the host.
type PluginReloader func(name string) (*PluginReloadResult, error)

// ConfigTool manages the active config via MCP.
type ConfigTool struct {
	noProjectStore *plugin.ProtocolError
	resolved       *config.ResolvedConfig
	projectRoot    string
	mu             sync.Mutex
	reloader       PluginReloader
	// keySet also accepts plugin-contributed config keys (declared by active
	// plugins). Nil means host keys only, preserving the pre-mechanism behavior
	// for callers/tests that construct the tool without one.
	keySet *config.KeySet
}

type configErrorPayload struct {
	Code         string                   `json:"code"`
	Message      string                   `json:"message"`
	Key          string                   `json:"key,omitempty"`
	ConfigPath   string                   `json:"config_path,omitempty"`
	ExpectedType string                   `json:"expected_type,omitempty"`
	ReceivedType string                   `json:"received_type,omitempty"`
	Issues       []config.ValidationIssue `json:"issues,omitempty"`
	SuggestedFix string                   `json:"suggested_fix,omitempty"`
}

func NewConfigTool(resolved *config.ResolvedConfig, projectRoot string, keySet ...*config.KeySet) *ConfigTool {
	var ks *config.KeySet
	if len(keySet) > 0 {
		ks = keySet[0]
	}
	return &ConfigTool{resolved: resolved, projectRoot: projectRoot, keySet: ks}
}

// SetPluginReloader wires the host's plugin reload callback into the config
// tool. Once set, the `reload_plugin` action becomes available; callers that
// invoke `reload_plugin` without a wired reloader get a clear error explaining
// the host build does not expose plugin reload.
func (t *ConfigTool) SetPluginReloader(fn PluginReloader) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reloader = fn
}

func (t *ConfigTool) Definition() gomcp.Tool {
	return gomcp.NewTool("config",
		gomcp.WithDescription("Manage active weft configuration and plugin runtime."),
		gomcp.WithString("action",
			gomcp.Required(),
			gomcp.Description("Operation to perform"),
			gomcp.Enum("list", "get", "set", "unset", "reload_plugin"),
		),
		gomcp.WithString("key",
			gomcp.Description("Config key for get/set/unset"),
		),
		gomcp.WithString("value",
			gomcp.Description("Config value for set. Complex values such as review_roots and plugins must be passed as JSON strings."),
		),
		gomcp.WithString("scope",
			gomcp.Description("Tier to write for set/unset. When omitted, the active config scope is used."),
			gomcp.Enum("project", "user"),
		),
		gomcp.WithString("name",
			gomcp.Description("Plugin name for reload_plugin. Must match a disk-installed plugin; embedded plugins cannot be reloaded."),
		),
	)
}

func (t *ConfigTool) SetNoProjectStore(refusal *plugin.ProtocolError) {
	t.noProjectStore = refusal
}

func (t *ConfigTool) Handle(_ context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	action, _ := req.Params.Arguments["action"].(string)

	if refusal := t.noProjectStore; refusal != nil {
		projectWrite := (action == "set" || action == "unset") && StringArg(req.Params.Arguments, "scope") == "project"
		if projectWrite || action == "reload_plugin" {
			return protocolErrorResult(refusal.Code, refusal.Message, refusal.Details), nil
		}
	}
	switch action {
	case "list":
		return t.handleList()
	case "get":
		return t.handleGet(req.Params.Arguments)
	case "set":
		return t.handleSet(req.Params.Arguments)
	case "unset":
		return t.handleUnset(req.Params.Arguments)
	case "reload_plugin":
		return t.handleReloadPlugin(req.Params.Arguments)
	default:
		return gomcp.NewToolResultError(fmt.Sprintf("unknown action: %q", action)), nil
	}
}

// handleReloadPlugin tears down and re-spawns the named plugin via the host's
// injected reloader. Used by plugin authors to iterate on a binary without
// restarting Claude Code's MCP session. The reloader is responsible for
// firing the host's tools-changed notification stream so the new tool catalog
// reaches the connected client via notifications/tools/list_changed.
func (t *ConfigTool) handleReloadPlugin(args map[string]any) (*gomcp.CallToolResult, error) {
	name := StringArg(args, "name")
	if name == "" {
		return gomcp.NewToolResultError("invalid: name is required for reload_plugin"), nil
	}
	t.mu.Lock()
	reloader := t.reloader
	t.mu.Unlock()
	if reloader == nil {
		return gomcp.NewToolResultError("plugin reload is not supported in this build of the host (no reloader registered)"), nil
	}
	result, err := reloader(name)
	if err != nil {
		return gomcp.NewToolResultError(fmt.Sprintf("reload failed: %v", err)), nil
	}
	return JsonResult(map[string]any{
		"plugin":                       result.Plugin,
		"new_version":                  result.NewVersion,
		"previously_active_components": result.PreviouslyActiveComps,
		"reactivated_components":       result.ReactivatedComps,
	})
}

func (t *ConfigTool) handleList() (*gomcp.CallToolResult, error) {
	cfg, err := t.loadActiveConfig()
	if err != nil {
		return structuredConfigError(err)
	}

	out := map[string]any{
		"export.enabled":             cfg.ExportEnabled,
		"install.auto_sync_disabled": cfg.AutoSyncDisabled,
		"plugins":                    cfg.Plugins,
		"plugins_disabled":           cfg.PluginsDisabled,
		config.CommitIdentityKey:     cfg.CommitIdentity.String(),
		"process":                    cfg.Process,
		"review_roots":               cfg.ReviewRoots,
	}

	// Plugin-contributed keys (declared by active plugins) are listed alongside
	// the host keys, rendered from their resolved values.
	if resolved := t.resolvedSnapshot(); resolved != nil {
		for _, key := range t.keySet.PluginKeys() {
			if v, ok := pluginValueForKey(resolved, key); ok {
				out[key] = v
			} else {
				out[key] = nil
			}
		}
	}

	// Surface where the active config came from explicitly, rather than
	// leaving the caller to infer the scope. Per-key sources are required now
	// that the top-level scope alone cannot describe a merged config.
	if resolved := t.resolvedSnapshot(); resolved != nil {
		out["provenance"] = map[string]any{
			"scope":        string(resolved.Scope),
			"config_path":  resolved.ConfigPath,
			"project_root": resolved.ProjectRoot,
			"mode":         resolved.Mode,
			"key_sources":  resolved.KeySources,
		}
	}

	return JsonResult(out)
}

func (t *ConfigTool) handleGet(args map[string]any) (*gomcp.CallToolResult, error) {
	key := StringArg(args, "key")
	if key == "" {
		return gomcp.NewToolResultError("invalid: key is required"), nil
	}

	cfg, err := t.loadActiveConfig()
	if err != nil {
		return structuredConfigError(err)
	}

	value, ok := configValueForKey(cfg, key)
	if !ok {
		if _, isPlugin := t.keySet.PluginSpec(key); isPlugin {
			pv, _ := pluginValueForKey(t.resolvedSnapshot(), key)
			return JsonResult(map[string]any{"key": key, "value": pv})
		}
		return gomcp.NewToolResultError(fmt.Sprintf("unknown config key %q (valid keys: %s)", key, strings.Join(t.validKeys(), ", "))), nil
	}
	return JsonResult(map[string]any{"key": key, "value": value})
}

func (t *ConfigTool) handleSet(args map[string]any) (*gomcp.CallToolResult, error) {
	key := StringArg(args, "key")
	if key == "" {
		return gomcp.NewToolResultError("invalid: key is required"), nil
	}

	raw, ok := args["value"]
	if !ok {
		return gomcp.NewToolResultError("invalid: value is required"), nil
	}

	activeRoot, err := t.activeRoot()
	if err != nil {
		return structuredConfigError(err)
	}
	root, err := t.writeRoot(args)
	if err != nil {
		return structuredConfigError(err)
	}

	// A plugin-contributed key is not part of the typed Config: coerce the raw
	// value to its declared type, persist it, and report the resolved value.
	if spec, ok := t.keySet.PluginSpec(key); ok {
		typed, err := applyPluginConfigValue(spec, raw)
		if err != nil {
			return structuredConfigError(err)
		}
		if err := config.WriteKey(root, key, typed, t.keySet); err != nil {
			return structuredConfigError(fmt.Errorf("saving config: %w", err))
		}
		result := map[string]any{"key": key, "value": typed}
		if err := t.updateResolved(activeRoot); err != nil {
			result["resolve_warning"] = fmt.Sprintf("could not refresh effective config: %v", err)
		} else if pv, ok := pluginValueForKey(t.resolvedSnapshot(), key); ok {
			result["value"] = pv
		}
		return JsonResult(result)
	}

	// Set mutates only the selected tier. Resolving before the write would bake
	// inherited values from the other tier into this tier's file.
	cfg, err := config.Load(root)
	if err != nil {
		return structuredConfigError(err)
	}

	value, err := applyConfigValue(cfg, key, raw)
	if err != nil {
		return structuredConfigError(err)
	}
	if err := config.WriteKey(root, key, value); err != nil {
		return structuredConfigError(fmt.Errorf("saving config: %w", err))
	}
	result := map[string]any{"key": key, "value": value}

	// WriteKey may canonicalize plugins by pruning disabled-only entries. Read
	// the tier back so the set response reports the value actually persisted.
	writtenCfg, err := config.Load(root)
	if err != nil {
		// The durable write succeeded, so a post-write read failure is
		// diagnostic metadata rather than a failed set. The typed value remains
		// available as the best response value when the canonical file cannot
		// be re-read.
		result["reload_warning"] = fmt.Sprintf("could not reload the persisted value: %v", err)
	} else {
		writtenValue, _ := configValueForKey(writtenCfg, key)
		result["value"] = writtenValue
	}
	if err := t.updateResolved(activeRoot); err != nil {
		// Re-resolution refreshes only the in-memory view; it is not part of
		// the already-completed write transaction. Preserve success and tell
		// the caller that effective-value provenance could not be refreshed.
		result["resolve_warning"] = fmt.Sprintf("could not refresh effective config: %v", err)
	}

	return JsonResult(result)
}

func (t *ConfigTool) handleUnset(args map[string]any) (*gomcp.CallToolResult, error) {
	key := StringArg(args, "key")
	if key == "" {
		return gomcp.NewToolResultError("invalid: key is required"), nil
	}

	if strings.HasPrefix(key, "plugins.") {
		return gomcp.NewToolResultError(fmt.Sprintf(
			"plugins is stored as one value and is never merged per component, so %q cannot be individually unset. To disable one component on this MCP surface, set the whole plugins object with `config action=set key=plugins value=<JSON object with that component set to false>` (this surface does not accept dotted plugins keys), or drop this tier's entire plugins value with `config action=unset key=plugins` to inherit the other tier's.",
			key,
		)), nil
	}

	_, isPluginKey := t.keySet.PluginSpec(key)
	if !isPluginKey && !config.KnownKey(key) {
		return gomcp.NewToolResultError(fmt.Sprintf("unknown config key %q (valid keys: %s)", key, strings.Join(t.validKeys(), ", "))), nil
	}

	activeRoot, err := t.activeRoot()
	if err != nil {
		return structuredConfigError(err)
	}
	root, err := t.writeRoot(args)
	if err != nil {
		return structuredConfigError(err)
	}

	removed, err := config.DeleteKey(root, key, t.keySet)
	if err != nil {
		return structuredConfigError(fmt.Errorf("unsetting config: %w", err))
	}
	result := map[string]any{"key": key, "removed": removed}
	if err := t.updateResolved(activeRoot); err != nil {
		result["resolve_warning"] = fmt.Sprintf("could not refresh effective config: %v", err)
	} else {
		snapshot := t.resolvedSnapshot()
		if isPluginKey {
			result["effective_value"], _ = pluginValueForKey(snapshot, key)
		} else {
			result["effective_value"], _ = configValueForKey(snapshot.Config, key)
		}
	}
	return JsonResult(result)
}

func (t *ConfigTool) loadActiveConfig() (*config.Config, error) {
	root, err := t.activeRoot()
	if err != nil {
		return nil, err
	}
	resolved, err := config.ResolveWithKeys(root, t.keySet)
	if err != nil {
		return nil, err
	}
	t.storeResolved(resolved)
	return resolved.Config, nil
}

func (t *ConfigTool) activeRoot() (string, error) {
	resolved := t.resolvedSnapshot()
	if resolved != nil && resolved.Scope == config.ScopeProject {
		if t.projectRoot != "" {
			return t.projectRoot, nil
		}
		if resolved.ProjectRoot != "" {
			return resolved.ProjectRoot, nil
		}
	}
	return os.UserHomeDir()
}

func (t *ConfigTool) writeRoot(args map[string]any) (string, error) {
	scope := StringArg(args, "scope")
	switch scope {
	case "":
		return t.activeRoot()
	case string(config.ScopeUser):
		return os.UserHomeDir()
	case string(config.ScopeProject):
		if t.projectRoot != "" {
			return t.projectRoot, nil
		}
		if resolved := t.resolvedSnapshot(); resolved != nil && resolved.ProjectRoot != "" {
			return resolved.ProjectRoot, nil
		}
		return "", errors.New("scope=project requires an available project root")
	default:
		return "", fmt.Errorf("invalid scope %q (valid scopes: project, user)", scope)
	}
}

// updateResolved re-runs tier resolution after a write instead of caching the
// single tier that was mutated. Otherwise a subsequent get/list could display
// an unmerged value that differs from what consumers actually obey.
func (t *ConfigTool) updateResolved(root string) error {
	resolved, err := config.ResolveWithKeys(root, t.keySet)
	if err != nil {
		return err
	}
	t.storeResolved(resolved)
	return nil
}

func (t *ConfigTool) storeResolved(resolved *config.ResolvedConfig) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resolved = cloneResolvedConfig(resolved)
}

func (t *ConfigTool) resolvedSnapshot() *config.ResolvedConfig {
	t.mu.Lock()
	defer t.mu.Unlock()
	return cloneResolvedConfig(t.resolved)
}

func cloneResolvedConfig(resolved *config.ResolvedConfig) *config.ResolvedConfig {
	if resolved == nil {
		return nil
	}
	out := *resolved
	out.Config = resolved.Clone()
	if resolved.KeySources != nil {
		out.KeySources = make(map[string]config.Scope, len(resolved.KeySources))
		for key, scope := range resolved.KeySources {
			out.KeySources[key] = scope
		}
	}
	// PluginValues must be deep-copied: a plain struct copy aliases the map, and
	// json.RawMessage is a []byte, so both the map and each value are copied.
	// Otherwise a mutation of the clone's plugin values races the original across
	// concurrent config tool operations.
	// PluginValues must be deep-copied: a plain struct copy aliases the map, and
	// json.RawMessage is a []byte, so both the map and each value are copied.
	// Otherwise a mutation of the clone's plugin values races the original across
	// concurrent config tool operations.
	if resolved.PluginValues != nil {
		out.PluginValues = make(map[string]json.RawMessage, len(resolved.PluginValues))
		for key, raw := range resolved.PluginValues {
			cp := make(json.RawMessage, len(raw))
			copy(cp, raw)
			out.PluginValues[key] = cp
		}
	}
	return &out
}

// validKeys returns the host keys plus any declared plugin keys, for error
// hints. Nil-safe on the KeySet.
func (t *ConfigTool) validKeys() []string {
	if t.keySet != nil {
		return t.keySet.All()
	}
	return config.Keys()
}

// pluginValueForKey decodes a resolved plugin-contributed value from raw JSON to
// a Go value (bool/string/[]string). Absent key returns (nil, false).
func pluginValueForKey(resolved *config.ResolvedConfig, key string) (any, bool) {
	if resolved == nil || resolved.PluginValues == nil {
		return nil, false
	}
	raw, ok := resolved.PluginValues[key]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw), true
	}
	return v, true
}

// applyPluginConfigValue coerces an MCP argument to the Go value matching a
// declared plugin key's type, for the write path.
func applyPluginConfigValue(spec config.PluginKeySpec, raw any) (any, error) {
	switch spec.Type {
	case config.PluginKeyBool:
		return expectBoolValue(spec.Name, raw)
	case config.PluginKeyString:
		return expectStringValue(spec.Name, raw, "string")
	case config.PluginKeyStringList:
		text, err := expectStringValue(spec.Name, raw, "JSON string array")
		if err != nil {
			return nil, err
		}
		var list []string
		if err := json.Unmarshal([]byte(text), &list); err != nil {
			return nil, newConfigValueError("invalid_config_value", spec.Name, fmt.Sprintf("invalid JSON for %s (expected string array): %v", spec.Name, err), "JSON string array", raw, "")
		}
		return list, nil
	default:
		return nil, fmt.Errorf("config key %q has unsupported type %q", spec.Name, spec.Type)
	}
}

func configValueForKey(cfg *config.Config, key string) (any, bool) {
	switch key {
	case "export.enabled":
		return cfg.ExportEnabled, true
	case "install.auto_sync_disabled":
		return cfg.AutoSyncDisabled, true
	case "plugins":
		return cfg.Plugins, true
	case "plugins_disabled":
		return cfg.PluginsDisabled, true
	case config.CommitIdentityKey:
		return cfg.CommitIdentity.String(), true
	case "process":
		return cfg.Process, true
	case "review_roots":
		return cfg.ReviewRoots, true
	default:
		return nil, false
	}
}

func applyConfigValue(cfg *config.Config, key string, raw any) (any, error) {
	switch key {
	case "export.enabled":
		v, err := expectBoolValue(key, raw)
		if err != nil {
			return nil, err
		}
		cfg.ExportEnabled = v
		return cfg.ExportEnabled, nil
	case "install.auto_sync_disabled":
		v, err := expectBoolValue(key, raw)
		if err != nil {
			return nil, err
		}
		cfg.AutoSyncDisabled = v
		return cfg.AutoSyncDisabled, nil
	case config.CommitIdentityKey:
		text, _ := raw.(string)
		identity, err := config.ParseCommitIdentity(text)
		if err != nil {
			return nil, newConfigValueError("invalid_config_value", key, err.Error(), "Name <email>", nil, "")
		}
		cfg.CommitIdentity = identity
		return identity.String(), nil
	case "process":
		v, err := expectStringValue(key, raw, "string process name")
		if err != nil {
			return nil, err
		}
		if err := config.ValidateProcessName(v); err != nil {
			return nil, newConfigValueError("invalid_config_value", key, fmt.Sprintf("process must be a process name, not %q: %v", v, err), "string process name", raw, `Use a process name such as "software-engineering", "default", or "simple-pipeline".`)
		}
		cfg.Process = v
		return cfg.Process, nil
	case "review_roots":
		text, err := expectStringValue(key, raw, "JSON string array")
		if err != nil {
			return nil, err
		}
		var roots []string
		if err := json.Unmarshal([]byte(text), &roots); err != nil {
			return nil, newConfigValueError("invalid_config_value", key, fmt.Sprintf("invalid JSON for review_roots (expected string array): %v", err), "JSON string array", raw, "")
		}
		if err := config.ValidateReviewRoots(roots); err != nil {
			return nil, err
		}
		cfg.ReviewRoots = roots
		return cfg.ReviewRoots, nil
	case "plugins":
		text, err := expectStringValue(key, raw, "JSON object")
		if err != nil {
			return nil, err
		}
		var plugins map[string]config.PluginConfig
		if err := json.Unmarshal([]byte(text), &plugins); err != nil {
			return nil, newConfigValueError("invalid_config_value", key, fmt.Sprintf("invalid JSON for plugins: %v", err), "JSON object", raw, "")
		}
		cfg.Plugins = plugins
		return cfg.Plugins, nil
	case "plugins_disabled":
		text, err := expectStringValue(key, raw, "JSON string array")
		if err != nil {
			return nil, err
		}
		var disabled []string
		if err := json.Unmarshal([]byte(text), &disabled); err != nil {
			return nil, newConfigValueError("invalid_config_value", key, fmt.Sprintf("invalid JSON for plugins_disabled (expected string array): %v", err), "JSON string array", raw, "")
		}
		cfg.PluginsDisabled = disabled
		return cfg.PluginsDisabled, nil
	default:
		return nil, fmt.Errorf("unknown config key %q (valid keys: %s)", key, strings.Join(config.Keys(), ", "))
	}
}

func expectStringValue(key string, raw any, expected string) (string, error) {
	if v, ok := raw.(string); ok {
		return v, nil
	}
	return "", newConfigValueError("invalid_config_type", key, fmt.Sprintf("%s expects %s", key, expected), expected, raw, "")
}

func expectBoolValue(key string, raw any) (bool, error) {
	switch v := raw.(type) {
	case bool:
		return v, nil
	case string:
		parsed, err := strconv.ParseBool(v)
		if err != nil {
			return false, newConfigValueError("invalid_config_value", key, fmt.Sprintf("invalid boolean value %q (use true or false)", v), "boolean", raw, "")
		}
		return parsed, nil
	default:
		return false, newConfigValueError("invalid_config_type", key, fmt.Sprintf("%s expects a boolean", key), "boolean", raw, "")
	}
}

func newConfigValueError(code, key, message, expectedType string, raw any, suggestedFix string) error {
	payload, _ := json.Marshal(configErrorPayload{
		Code:         code,
		Message:      message,
		Key:          key,
		ExpectedType: expectedType,
		ReceivedType: receivedType(raw),
		SuggestedFix: suggestedFix,
	})
	return errors.New(string(payload))
}

func structuredConfigError(err error) (*gomcp.CallToolResult, error) {
	var validationErr *config.ValidationError
	if errors.As(err, &validationErr) {
		payload, _ := json.Marshal(configErrorPayload{
			Code:       "invalid_config",
			Message:    "the active config is invalid",
			ConfigPath: validationErr.Path,
			Issues:     validationErr.Issues,
		})
		return gomcp.NewToolResultError(string(payload)), nil
	}

	// Anything that is not a structured validation error is returned verbatim.
	// There is deliberately no json.Valid() branch here: a caller cannot tell a
	// JSON-shaped error string from any other error string when both are passed
	// through unchanged, so branching on it only implied a distinction the code
	// did not make.
	return gomcp.NewToolResultError(err.Error()), nil
}

func receivedType(raw any) string {
	switch raw.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		return "number"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", raw)
	}
}
