package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/mcp"
)

func newConfigTool(t *testing.T) (*mcp.ConfigTool, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatalf("write empty project config: %v", err)
	}
	resolved := &config.ResolvedConfig{
		Config:      config.Default(),
		Scope:       config.ScopeProject,
		ConfigPath:  filepath.Join(root, ".weft", "config.json"),
		ProjectRoot: root,
	}
	return mcp.NewConfigTool(resolved, root), root
}

func callConfigTool(t *testing.T, tool *mcp.ConfigTool, args map[string]any) *gomcp.CallToolResult {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "config"
	req.Params.Arguments = args

	result, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle returned unexpected error: %v", err)
	}
	return result
}

func configResultText(t *testing.T, result *gomcp.CallToolResult) string {
	t.Helper()
	if len(result.Content) == 0 {
		t.Fatal("result has no content")
	}
	return result.Content[0].(gomcp.TextContent).Text
}

func configResultObject(t *testing.T, result *gomcp.CallToolResult) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(configResultText(t, result)), &payload); err != nil {
		t.Fatalf("unmarshal config result: %v", err)
	}
	return payload
}

func TestConfigDefinitionIncludesOptionalWriteScope(t *testing.T) {
	definition := mcp.NewConfigTool(nil, "").Definition()
	scope, ok := definition.InputSchema.Properties["scope"].(map[string]any)
	if !ok {
		t.Fatalf("scope schema = %#v, want object", definition.InputSchema.Properties["scope"])
	}
	enum, ok := scope["enum"].([]string)
	if !ok {
		t.Fatalf("scope enum = %#v, want []string", scope["enum"])
	}
	if len(enum) != 2 || enum[0] != "project" || enum[1] != "user" {
		t.Fatalf("scope enum = %v, want [project user]", enum)
	}
}

func TestConfigSurfaceHandlesEveryGenericKey(t *testing.T) {
	for _, key := range config.Keys() {
		t.Run(key, func(t *testing.T) {
			tool, root := newConfigTool(t)
			var value any
			switch key {
			case "export.enabled", "install.auto_sync_disabled":
				value = true
			case "plugins":
				value = `{"sync-test":{"gates":true}}`
			case "plugins_disabled":
				value = `["legacy-plugin"]`
			case config.CommitIdentityKey:
				value = "Fixture <fixture@example.invalid>"
			case "process":
				value = "software-engineering"
			case "review_roots":
				value = `["` + filepath.ToSlash(root) + `"]`
			default:
				t.Fatalf("test value missing for config key %q", key)
			}

			setResult := callConfigTool(t, tool, map[string]any{
				"action": "set",
				"key":    key,
				"value":  value,
			})
			if setResult.IsError {
				t.Fatalf("set does not handle %q: %s", key, configResultText(t, setResult))
			}

			getResult := callConfigTool(t, tool, map[string]any{
				"action": "get",
				"key":    key,
			})
			if getResult.IsError {
				t.Fatalf("get does not handle %q: %s", key, configResultText(t, getResult))
			}
			if got := configResultObject(t, getResult)["key"]; got != key {
				t.Fatalf("get key = %#v, want %q", got, key)
			}

			unsetResult := callConfigTool(t, tool, map[string]any{
				"action": "unset",
				"key":    key,
			})
			if unsetResult.IsError {
				t.Fatalf("unset does not handle %q: %s", key, configResultText(t, unsetResult))
			}
			// A no-op handler that returns success would satisfy an
			// error-free assertion alone. The key was just written by the set
			// above, so an unset that reports removed=false did not act.
			if got := configResultObject(t, unsetResult)["removed"]; got != true {
				t.Fatalf("unset %q removed = %#v, want true", key, got)
			}

			getAfterUnsetResult := callConfigTool(t, tool, map[string]any{
				"action": "get",
				"key":    key,
			})
			if getAfterUnsetResult.IsError {
				t.Fatalf("get after unset does not handle %q: %s", key, configResultText(t, getAfterUnsetResult))
			}

			listResult := callConfigTool(t, tool, map[string]any{"action": "list"})
			if listResult.IsError {
				t.Fatalf("list failed for %q: %s", key, configResultText(t, listResult))
			}
			if _, present := configResultObject(t, listResult)[key]; !present {
				t.Fatalf("list does not include config key %q", key)
			}
		})
	}
}

func TestConfigUnsetReturnsRemovedFlag(t *testing.T) {
	tool, _ := newConfigTool(t)
	setResult := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "process",
		"value":  "software-engineering",
	})
	if setResult.IsError {
		t.Fatalf("set returned error: %s", configResultText(t, setResult))
	}

	first := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"key":    "process",
	})
	if first.IsError {
		t.Fatalf("first unset returned error: %s", configResultText(t, first))
	}
	if got := configResultObject(t, first)["removed"]; got != true {
		t.Fatalf("first unset removed = %#v, want true", got)
	}

	second := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"key":    "process",
	})
	if second.IsError {
		t.Fatalf("second unset returned error: %s", configResultText(t, second))
	}
	if got := configResultObject(t, second)["removed"]; got != false {
		t.Fatalf("second unset removed = %#v, want false", got)
	}
}

func TestConfigUnsetScopeUserTargetsUserTier(t *testing.T) {
	tool, root := newConfigTool(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	if err := config.WriteKey(home, "process", "user-proc"); err != nil {
		t.Fatalf("write user process: %v", err)
	}
	if err := config.WriteKey(root, "process", "project-proc"); err != nil {
		t.Fatalf("write project process: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"scope":  "user",
		"key":    "process",
	})
	if result.IsError {
		t.Fatalf("unset scope=user returned error: %s", configResultText(t, result))
	}
	if got := configResultObject(t, result)["removed"]; got != true {
		t.Fatalf("removed = %#v, want true", got)
	}
	userDefines, err := config.TierDefinesKey(home, "process")
	if err != nil {
		t.Fatalf("check user process presence: %v", err)
	}
	if userDefines {
		t.Fatal("scope=user left process in the user tier")
	}
	projectDefines, err := config.TierDefinesKey(root, "process")
	if err != nil {
		t.Fatalf("check project process presence: %v", err)
	}
	if !projectDefines {
		t.Fatal("scope=user removed process from the project tier")
	}
}

func TestConfigUnsetUnknownKey(t *testing.T) {
	tool, _ := newConfigTool(t)
	result := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"key":    "unknown.key",
	})
	if !result.IsError {
		t.Fatal("unset accepted an unknown key")
	}
	message := configResultText(t, result)
	if !strings.Contains(message, "unknown.key") {
		t.Fatalf("error = %q, want unknown key", message)
	}
	for _, key := range config.Keys() {
		if !strings.Contains(message, key) {
			t.Errorf("error = %q, missing valid key %q", message, key)
		}
	}
}

func TestConfigUnsetPluginDottedKeyGuidance(t *testing.T) {
	tool, _ := newConfigTool(t)
	result := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"key":    "plugins.example-cloud.gates",
	})
	if !result.IsError {
		t.Fatal("unset accepted a dotted plugins key without tailored guidance")
	}
	message := configResultText(t, result)
	// The message must explain WHY per-component absence is meaningless.
	if !strings.Contains(message, "never merged per component") {
		t.Fatalf("error = %q, want explanation that plugins is never merged per component", message)
	}
	// It must echo the offending dotted key.
	if !strings.Contains(message, "plugins.example-cloud.gates") {
		t.Fatalf("error = %q, want the offending key echoed", message)
	}
	// It must name MCP-supported alternatives.
	if !strings.Contains(message, "config action=set key=plugins") {
		t.Fatalf("error = %q, want the whole-object set alternative", message)
	}
	if !strings.Contains(message, "config action=unset key=plugins") {
		t.Fatalf("error = %q, want the unset-whole-plugins alternative", message)
	}
	// It must NOT emit the CLI's advice that the MCP set surface cannot honor
	// (a dotted-key `set ... false`), which would be a worse bug than the one fixed.
	if strings.Contains(message, "plugins.example-cloud.gates false") {
		t.Fatalf("error = %q, must not suggest a dotted-key set the MCP surface cannot perform", message)
	}
}

func TestConfigUnsetReresolvesEffectiveValue(t *testing.T) {
	tool, root := newConfigTool(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	if err := config.WriteKey(home, "process", "user-proc"); err != nil {
		t.Fatalf("write user process: %v", err)
	}
	if err := config.WriteKey(root, "process", "project-proc"); err != nil {
		t.Fatalf("write project process: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{
		"action": "unset",
		"key":    "process",
	})
	if result.IsError {
		t.Fatalf("unset returned error: %s", configResultText(t, result))
	}
	payload := configResultObject(t, result)
	if got := payload["effective_value"]; got != "user-proc" {
		t.Fatalf("effective_value = %#v, want user-proc", got)
	}
	if _, present := payload["value"]; present {
		t.Fatalf("unset response unexpectedly used set-only value field: %#v", payload)
	}
}

func TestConfigDefinitionIncludesUnsetAction(t *testing.T) {
	definition := mcp.NewConfigTool(nil, "").Definition()
	action, ok := definition.InputSchema.Properties["action"].(map[string]any)
	if !ok {
		t.Fatalf("action schema = %#v, want object", definition.InputSchema.Properties["action"])
	}
	enum, ok := action["enum"].([]string)
	if !ok {
		t.Fatalf("action enum = %#v, want []string", action["enum"])
	}
	for _, candidate := range enum {
		if candidate == "unset" {
			return
		}
	}
	t.Fatalf("action enum = %v, want unset", enum)
}

func TestConfigInstallAutoSyncDisabledRoundTrip(t *testing.T) {
	tool, _ := newConfigTool(t)
	setResult := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "install.auto_sync_disabled",
		"value":  "true",
	})
	if setResult.IsError {
		t.Fatalf("set returned error: %s", configResultText(t, setResult))
	}
	if got := configResultObject(t, setResult)["value"]; got != true {
		t.Fatalf("set value = %#v, want true", got)
	}

	getResult := callConfigTool(t, tool, map[string]any{
		"action": "get",
		"key":    "install.auto_sync_disabled",
	})
	if getResult.IsError {
		t.Fatalf("get returned error: %s", configResultText(t, getResult))
	}
	if got := configResultObject(t, getResult)["value"]; got != true {
		t.Fatalf("get value = %#v, want true", got)
	}
}

func TestConfigSetPluginsReturnsPersistedPrunedValue(t *testing.T) {
	tool, root := newConfigTool(t)
	setResult := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "plugins",
		"value":  `{"disabled-only":{"gates":false}}`,
	})
	if setResult.IsError {
		t.Fatalf("set returned error: %s", configResultText(t, setResult))
	}
	value, ok := configResultObject(t, setResult)["value"].(map[string]any)
	if !ok || len(value) != 0 {
		t.Fatalf("set value = %#v, want persisted empty plugin object", configResultObject(t, setResult)["value"])
	}

	cfg, err := config.Load(root)
	if err != nil {
		t.Fatalf("load written tier: %v", err)
	}
	if cfg.Plugins == nil || len(cfg.Plugins) != 0 {
		t.Fatalf("written plugins = %#v, want non-nil empty map", cfg.Plugins)
	}
}

func TestConfigSetReresolvesMergedView(t *testing.T) {
	tool, _ := newConfigTool(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	if err := config.WriteKey(home, "export.enabled", true); err != nil {
		t.Fatalf("write inherited user value: %v", err)
	}

	setResult := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "process",
		"value":  "software-engineering",
	})
	if setResult.IsError {
		t.Fatalf("set returned error: %s", configResultText(t, setResult))
	}

	getResult := callConfigTool(t, tool, map[string]any{
		"action": "get",
		"key":    "export.enabled",
	})
	if getResult.IsError {
		t.Fatalf("get returned error: %s", configResultText(t, getResult))
	}
	if got := configResultObject(t, getResult)["value"]; got != true {
		t.Fatalf("inherited export.enabled after unrelated set = %#v, want true", got)
	}

	listResult := callConfigTool(t, tool, map[string]any{"action": "list"})
	payload := configResultObject(t, listResult)
	if got := payload["export.enabled"]; got != true {
		t.Fatalf("listed inherited export.enabled = %#v, want true", got)
	}
	provenance := payload["provenance"].(map[string]any)
	keySources := provenance["key_sources"].(map[string]any)
	if got := keySources["export.enabled"]; got != string(config.ScopeUser) {
		t.Fatalf("export.enabled source = %#v, want user", got)
	}
	if got := keySources["process"]; got != string(config.ScopeProject) {
		t.Fatalf("process source = %#v, want project", got)
	}
}

func TestConfigSetResolveFailureReturnsSuccessWarning(t *testing.T) {
	tool, root := newConfigTool(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	userDir := filepath.Join(home, ".weft")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("mkdir user config dir: %v", err)
	}
	userPath := filepath.Join(userDir, "config.json")
	if err := os.WriteFile(userPath, []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatalf("write invalid user config: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "export.enabled",
		"value":  true,
	})
	if result.IsError {
		t.Fatalf("durable set reported an error after resolve refresh failed: %s", configResultText(t, result))
	}
	payload := configResultObject(t, result)
	if got := payload["key"]; got != "export.enabled" {
		t.Fatalf("key = %#v, want export.enabled", got)
	}
	if got := payload["value"]; got != true {
		t.Fatalf("value = %#v, want true", got)
	}
	warning, ok := payload["resolve_warning"].(string)
	if !ok || !strings.Contains(warning, userPath) {
		t.Fatalf("resolve_warning = %#v, want invalid user config path %q", payload["resolve_warning"], userPath)
	}

	projectCfg, err := config.Load(root)
	if err != nil {
		t.Fatalf("load written project config: %v", err)
	}
	if !projectCfg.ExportEnabled {
		t.Fatal("project write did not persist export.enabled=true")
	}
}

func TestConfigSetScopeUserWritesUserTier(t *testing.T) {
	tool, root := newConfigTool(t)
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"scope":  "user",
		"key":    "export.enabled",
		"value":  true,
	})
	if result.IsError {
		t.Fatalf("set scope=user returned error: %s", configResultText(t, result))
	}
	userCfg, err := config.Load(home)
	if err != nil {
		t.Fatalf("load user config: %v", err)
	}
	if !userCfg.ExportEnabled {
		t.Fatal("scope=user did not write the user tier")
	}
	projectCfg, err := config.Load(root)
	if err != nil {
		t.Fatalf("load project config: %v", err)
	}
	if projectCfg.ExportEnabled {
		t.Fatal("scope=user unexpectedly wrote the project tier")
	}
}

func TestConfigSetScopeProjectRequiresProjectRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	tool := mcp.NewConfigTool(&config.ResolvedConfig{
		Config:     config.Default(),
		Scope:      config.ScopeUser,
		ConfigPath: filepath.Join(home, ".weft", "config.json"),
	}, "")

	result := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"scope":  "project",
		"key":    "export.enabled",
		"value":  true,
	})
	if !result.IsError {
		t.Fatal("scope=project succeeded without a project root")
	}
	if got := configResultText(t, result); !strings.Contains(got, "requires an available project root") {
		t.Fatalf("error = %q, want missing project root guidance", got)
	}
}

func TestConfigSetRejectsBooleanProcessValue(t *testing.T) {
	tool, _ := newConfigTool(t)

	result := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "process",
		"value":  true,
	})
	if !result.IsError {
		t.Fatal("expected isError=true for boolean process value")
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(configResultText(t, result)), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	if payload["code"] != "invalid_config_type" {
		t.Fatalf("code = %v, want invalid_config_type", payload["code"])
	}
	if payload["key"] != "process" {
		t.Fatalf("key = %v, want process", payload["key"])
	}
	if payload["received_type"] != "boolean" {
		t.Fatalf("received_type = %v, want boolean", payload["received_type"])
	}
	msg, _ := payload["message"].(string)
	if !strings.Contains(msg, "process") {
		t.Fatalf("message should mention process, got %q", msg)
	}
}

func TestConfigListReturnsStructuredErrorForInvalidConfig(t *testing.T) {
	tool, root := newConfigTool(t)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{"process":"true"}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{"action": "list"})
	if !result.IsError {
		t.Fatal("expected invalid config to return isError=true")
	}

	var payload struct {
		Code       string `json:"code"`
		Message    string `json:"message"`
		ConfigPath string `json:"config_path"`
		Issues     []struct {
			Field string `json:"field"`
		} `json:"issues"`
	}
	if err := json.Unmarshal([]byte(configResultText(t, result)), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}

	if payload.Code != "invalid_config" {
		t.Fatalf("code = %q, want invalid_config", payload.Code)
	}
	if payload.ConfigPath == "" {
		t.Fatal("expected config_path in payload")
	}
	if len(payload.Issues) == 0 || payload.Issues[0].Field != "process" {
		t.Fatalf("expected first issue for process, got %+v", payload.Issues)
	}
}

func TestConfigListExposesProvenance(t *testing.T) {
	tool, root := newConfigTool(t)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	result := callConfigTool(t, tool, map[string]any{"action": "list"})
	if result.IsError {
		t.Fatalf("list returned error: %s", configResultText(t, result))
	}

	var payload struct {
		Provenance struct {
			Scope       string                  `json:"scope"`
			ConfigPath  string                  `json:"config_path"`
			ProjectRoot string                  `json:"project_root"`
			KeySources  map[string]config.Scope `json:"key_sources"`
		} `json:"provenance"`
	}
	if err := json.Unmarshal([]byte(configResultText(t, result)), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Provenance.Scope != string(config.ScopeProject) {
		t.Errorf("provenance.scope = %q, want %q", payload.Provenance.Scope, config.ScopeProject)
	}
	if payload.Provenance.ConfigPath == "" {
		t.Error("expected provenance.config_path to be set")
	}
	if payload.Provenance.ProjectRoot != root {
		t.Errorf("provenance.project_root = %q, want %q", payload.Provenance.ProjectRoot, root)
	}
	if payload.Provenance.KeySources == nil {
		t.Error("expected provenance.key_sources to be present")
	}
}

func TestConfigReloadPlugin_MissingName(t *testing.T) {
	tool, _ := newConfigTool(t)
	tool.SetPluginReloader(func(_ string) (*mcp.PluginReloadResult, error) {
		t.Fatal("reloader should not be invoked when name is missing")
		return nil, nil
	})

	result := callConfigTool(t, tool, map[string]any{"action": "reload_plugin"})
	if !result.IsError {
		t.Fatal("expected error when name is missing")
	}
	if !strings.Contains(configResultText(t, result), "name is required") {
		t.Fatalf("error text = %q, want mention of 'name is required'", configResultText(t, result))
	}
}

func TestConfigReloadPlugin_NoReloaderRegistered(t *testing.T) {
	tool, _ := newConfigTool(t)
	// Deliberately do NOT call SetPluginReloader.

	result := callConfigTool(t, tool, map[string]any{
		"action": "reload_plugin",
		"name":   "anything",
	})
	if !result.IsError {
		t.Fatal("expected error when reloader is not registered")
	}
	if !strings.Contains(configResultText(t, result), "not supported") {
		t.Fatalf("error text = %q, want mention of 'not supported'", configResultText(t, result))
	}
}

func TestConfigReloadPlugin_SuccessReturnsResult(t *testing.T) {
	tool, _ := newConfigTool(t)
	tool.SetPluginReloader(func(name string) (*mcp.PluginReloadResult, error) {
		if name != "my-plugin" {
			t.Errorf("reloader received name = %q, want %q", name, "my-plugin")
		}
		return &mcp.PluginReloadResult{
			Plugin:                "my-plugin",
			NewVersion:            "2.0.0",
			PreviouslyActiveComps: []string{"gates"},
			ReactivatedComps:      []string{"gates"},
		}, nil
	})

	result := callConfigTool(t, tool, map[string]any{
		"action": "reload_plugin",
		"name":   "my-plugin",
	})
	if result.IsError {
		t.Fatalf("expected success, got error: %s", configResultText(t, result))
	}

	var payload struct {
		Plugin                string   `json:"plugin"`
		NewVersion            string   `json:"new_version"`
		PreviouslyActiveComps []string `json:"previously_active_components"`
		ReactivatedComps      []string `json:"reactivated_components"`
	}
	if err := json.Unmarshal([]byte(configResultText(t, result)), &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if payload.Plugin != "my-plugin" || payload.NewVersion != "2.0.0" {
		t.Errorf("payload = %+v, want plugin=my-plugin version=2.0.0", payload)
	}
	if len(payload.ReactivatedComps) != 1 || payload.ReactivatedComps[0] != "gates" {
		t.Errorf("ReactivatedComps = %v, want [gates]", payload.ReactivatedComps)
	}
}

func TestConfigReloadPlugin_ReloaderErrorSurfaced(t *testing.T) {
	tool, _ := newConfigTool(t)
	tool.SetPluginReloader(func(_ string) (*mcp.PluginReloadResult, error) {
		return nil, &reloadErr{msg: "plugin not loaded"}
	})

	result := callConfigTool(t, tool, map[string]any{
		"action": "reload_plugin",
		"name":   "ghost",
	})
	if !result.IsError {
		t.Fatal("expected error from reloader to surface")
	}
	if !strings.Contains(configResultText(t, result), "plugin not loaded") {
		t.Fatalf("error text = %q, want to contain 'plugin not loaded'", configResultText(t, result))
	}
}

type reloadErr struct{ msg string }

func (r *reloadErr) Error() string { return r.msg }

func TestConfigSetDesignEnforcementRejected(t *testing.T) {
	tool, _ := newConfigTool(t)
	result := callConfigTool(t, tool, map[string]any{
		"action": "set",
		"key":    "design.enforcement_enabled",
		"value":  "false",
	})
	if !result.IsError {
		t.Fatal("config set accepted design.enforcement_enabled; it must be rejected as an unknown key")
	}
	message := configResultText(t, result)
	if !strings.Contains(message, "unknown config key") {
		t.Fatalf("error = %q, want unknown config key", message)
	}
}
