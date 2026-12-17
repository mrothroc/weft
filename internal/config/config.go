package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
)

// configFileName is the name of the config file within the .weft directory.
const configFileName = "config.json"

// configDirName is the name of the weft state directory within a config root.
const configDirName = ".weft"

// ConfigDir returns the directory holding root's config file. Callers outside
// this package must not rebuild the layout from string literals: the directory
// and file names are this package's business, and a second copy of them drifts.
func ConfigDir(root string) string { return filepath.Join(root, configDirName) }

// FilePath returns the absolute path of root's config file.
func FilePath(root string) string { return filepath.Join(ConfigDir(root), configFileName) }

// KnownKey reports whether key is one of the generic config keys in Keys().
// Exported because every write surface (CLI, MCP) must reject an unknown key
// before touching the filesystem, and three hand-rolled membership loops is
// three chances to disagree.
func KnownKey(key string) bool {
	for _, candidate := range Keys() {
		if key == candidate {
			return true
		}
	}
	return false
}

// PluginKeyType enumerates the value shapes a plugin-contributed config key can
// take. The set is intentionally limited to the three shapes the plugin
// ConfigSnapshot can carry (Strings + StringSlices): a bool and a string ride
// in Strings, a string list rides in StringSlices.
type PluginKeyType string

const (
	PluginKeyBool       PluginKeyType = "bool"
	PluginKeyString     PluginKeyType = "string"
	PluginKeyStringList PluginKeyType = "string_list"
)

// PluginKeySpec is a neutral declaration of one plugin-contributed config key.
// Core never names a specific plugin key as a Go literal, struct field, or json
// tag (lint-core-purity forbids that); specs are sourced from plugin manifests
// at runtime and injected into this package as data.
type PluginKeySpec struct {
	Name string
	Type PluginKeyType
}

// reservedPluginKeyPrefixes are config-key namespaces a plugin may NEVER
// declare. auth.* is sensitive host state resolved by a separate precedence
// path (internal/authconfig, manifest -> user -> project -> env), not this
// generic per-key mechanism; letting a plugin declare an auth.* config key
// would create two conflicting resolvers for the same key.
var reservedPluginKeyPrefixes = []string{"auth."}

// reservedPluginKeyNames are specific config-key names a plugin may NEVER
// declare even though they are not host Keys() members. design.enforcement_enabled
// is the load-bearing case: a prior operator-approved decision keeps the
// needs_design gate a fail-safe controlled by process definitions, not an
// operator config toggle. Because that key was removed from Keys(), the KnownKey
// guard alone would let an installed/third-party plugin re-introduce it as an
// operator-settable, tier-merged, forwarded key — this reservation forbids that
// (defense-in-depth / anti-lie), independent of whether any reader currently
// consumes it.
var reservedPluginKeyNames = map[string]string{
	"design.enforcement_enabled": "design enforcement is a fail-safe controlled by process definitions, not an operator config toggle",
}

// ReservedPluginKey reports whether name is reserved — i.e. a plugin may not
// declare it as a config key even though it is not a host Keys() member — and a
// human-readable reason. Exported so the manifest validator rejects reserved
// names at parse time with the same rule NewKeySet enforces defensively.
func ReservedPluginKey(name string) (reason string, reserved bool) {
	if r, ok := reservedPluginKeyNames[name]; ok {
		return r, true
	}
	for _, prefix := range reservedPluginKeyPrefixes {
		if strings.HasPrefix(name, prefix) {
			return "the " + prefix + "* namespace is reserved host state resolved by internal/authconfig, not plugin-contributed config", true
		}
	}
	return "", false
}

// KeySet bundles the host's built-in keys (Keys()) with the plugin-contributed
// keys declared by the active plugins. A nil *KeySet means "host keys only",
// which is the behavior every generic caller of this package still gets.
type KeySet struct {
	plugin map[string]PluginKeySpec
}

// NewKeySet builds a KeySet from plugin key specs. A spec whose name is empty,
// collides with a host key, or is reserved (see ReservedPluginKey) is dropped:
// host keys are authoritative and reserved keys are forbidden, so a plugin can
// never shadow one. Manifest validation rejects these earlier; this is the
// defensive last line for any spec that reaches NewKeySet another way (e.g. an
// installed plugin parsed elsewhere).
func NewKeySet(specs []PluginKeySpec) *KeySet {
	m := make(map[string]PluginKeySpec, len(specs))
	for _, s := range specs {
		if s.Name == "" || KnownKey(s.Name) {
			continue
		}
		if _, reserved := ReservedPluginKey(s.Name); reserved {
			continue
		}
		m[s.Name] = s
	}
	return &KeySet{plugin: m}
}

// Known reports whether key is a host key or a declared plugin key.
func (k *KeySet) Known(key string) bool {
	if KnownKey(key) {
		return true
	}
	if k == nil {
		return false
	}
	_, ok := k.plugin[key]
	return ok
}

// PluginSpec returns the declared spec for a plugin key and true, or the zero
// value and false when key is not a declared plugin key (host keys are not
// plugin keys and always return false here).
func (k *KeySet) PluginSpec(key string) (PluginKeySpec, bool) {
	if k == nil {
		return PluginKeySpec{}, false
	}
	s, ok := k.plugin[key]
	return s, ok
}

// PluginKeys returns the declared plugin key names, sorted. Nil receiver and
// empty set both return nil.
func (k *KeySet) PluginKeys() []string {
	if k == nil || len(k.plugin) == 0 {
		return nil
	}
	out := make([]string, 0, len(k.plugin))
	for name := range k.plugin {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// All returns the sorted union of host keys and declared plugin keys, used for
// the "valid keys" hint in unknown-key errors and for config list.
func (k *KeySet) All() []string {
	all := append([]string(nil), Keys()...)
	all = append(all, k.PluginKeys()...)
	sort.Strings(all)
	return all
}

// firstKeySet extracts the optional KeySet from a variadic parameter. The
// variadic form keeps every existing host-only caller of WriteKey/DeleteKey
// compiling unchanged; omitting it (or passing nil) means host keys only.
func firstKeySet(keySet []*KeySet) *KeySet {
	if len(keySet) > 0 {
		return keySet[0]
	}
	return nil
}

// validatePluginValue checks that a normalized (JSON-shaped) value matches the
// declared type of a plugin key. It runs on the write path so a mistyped
// `config set <plugin-key> <value>` is rejected before the file is touched.
func validatePluginValue(spec PluginKeySpec, normalized any) error {
	switch spec.Type {
	case PluginKeyBool:
		if _, ok := normalized.(bool); !ok {
			return fmt.Errorf("config key %q expects a boolean value", spec.Name)
		}
	case PluginKeyString:
		if _, ok := normalized.(string); !ok {
			return fmt.Errorf("config key %q expects a string value", spec.Name)
		}
	case PluginKeyStringList:
		arr, ok := normalized.([]any)
		if !ok {
			return fmt.Errorf("config key %q expects a string array value", spec.Name)
		}
		for _, e := range arr {
			if _, ok := e.(string); !ok {
				return fmt.Errorf("config key %q expects a string array value", spec.Name)
			}
		}
	default:
		return fmt.Errorf("config key %q has unsupported type %q", spec.Name, spec.Type)
	}
	return nil
}

var readFileFn = os.ReadFile

// Scope indicates which config tier is active.
type Scope string

const (
	ScopeUser    Scope = "user"    // ~/.weft/config.json
	ScopeProject Scope = "project" // <repo>/.weft/config.json
)

// ResolvedConfig wraps a Config with metadata about where it was loaded from.
type ResolvedConfig struct {
	*Config
	Scope       Scope  // which tier is active
	ConfigPath  string // absolute path to the active config file
	ProjectRoot string // "" when user scope (no project detected)
	// KeySources records which tier supplied each generic config key. Scope
	// alone cannot describe value provenance once project and user tiers are
	// resolved independently per key.
	KeySources map[string]Scope
	// PluginValues holds the resolved raw JSON values for plugin-contributed
	// config keys — those declared by active plugins via a KeySet, not the
	// host's own Keys(). Values are kept as raw JSON so core neither names nor
	// types any specific plugin key (lint-core-purity forbids that); the typed
	// Config above intentionally never carries them. Nil when Resolve was
	// called without a KeySet or no declared key was set in any tier.
	PluginValues map[string]json.RawMessage
	// Mode is retained as a reserved, always-empty field. The deployment-mode
	// concept (basic/local/cloud) was retired in favor of plugin source
	// precedence; a "mode" key in config.json is ignored (and warned about
	// once — see warnDeprecatedModeKey). The field stays so the auth status
	// surface can keep deriving a human-readable label from capability state
	// without a struct change, but Resolve never populates it from config.
	Mode string
}

// PluginConfig holds activation settings for a single plugin's component types.
//
// Note: "gates" is the embedded local gate activation signal; "review" is the
// transport component used by remote review providers. They are intentionally
// distinct bounded contexts.
type PluginConfig map[string]bool

var pluginComponentPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// Config holds per-project configuration settings. Its JSON tags are used only
// for decoding and validation; writes go through WriteKey so an explicit zero
// value remains present and cannot be confused with an omitted key.
type Config struct {
	CommitIdentity  CommitIdentity          `json:"managed.commit_identity,omitzero"`
	ExportEnabled   bool                    `json:"export.enabled"`
	Process         string                  `json:"process"`                // process name selected by the app layer
	ReviewRoots     []string                `json:"review_roots,omitempty"` // additional allowed dirs for code review ToolBridge
	Plugins         map[string]PluginConfig `json:"plugins,omitempty"`
	PluginsDisabled []string                `json:"plugins_disabled,omitempty"` // plugin names to skip at startup
	// AutoSyncDisabled opts out of the post-install client-asset refresh.
	// After `weft plugin install`/`remove`, weft re-syncs managed skills and
	// slash commands into the AI-client config dirs the user has already
	// onboarded; setting this to true suppresses that. The key is INVERTED
	// (…_disabled rather than …_enabled) so the Go bool zero value (false)
	// means "auto-sync on", which is the desired default, without *bool
	// tri-state plumbing.
	AutoSyncDisabled bool `json:"install.auto_sync_disabled,omitempty"`
}

// Clone returns a deep copy of the Config. A plain struct copy (clone := *c)
// is shallow: the ReviewRoots / PluginsDisabled slices and the Plugins map (a
// map of maps) stay aliased to the original, so a later mutation of one Config
// silently mutates the other. Clone copies every reference-typed field so the
// returned Config is fully independent. Returns nil for a nil receiver.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c
	if c.ReviewRoots != nil {
		out.ReviewRoots = append([]string(nil), c.ReviewRoots...)
	}
	if c.PluginsDisabled != nil {
		out.PluginsDisabled = append([]string(nil), c.PluginsDisabled...)
	}
	if c.Plugins != nil {
		out.Plugins = make(map[string]PluginConfig, len(c.Plugins))
		for name, pc := range c.Plugins {
			if pc == nil {
				out.Plugins[name] = nil
				continue
			}
			cpc := make(PluginConfig, len(pc))
			for comp, enabled := range pc {
				cpc[comp] = enabled
			}
			out.Plugins[name] = cpc
		}
	}
	return &out
}

// ValidationIssue describes a single config validation problem.
type ValidationIssue struct {
	Field   string `json:"field,omitempty"`
	Value   any    `json:"value,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Message string `json:"message"`
}

// ValidationError is returned when config contents are syntactically valid JSON
// but semantically invalid for weft.
type ValidationError struct {
	Path   string            `json:"path,omitempty"`
	Issues []ValidationIssue `json:"issues"`
}

func (e *ValidationError) Error() string {
	if e == nil {
		return ""
	}
	var b strings.Builder
	if e.Path != "" {
		fmt.Fprintf(&b, "invalid config %s: ", e.Path)
	}
	b.WriteString("config validation failed:\n")
	for i, issue := range e.Issues {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("  - ")
		if issue.Field != "" {
			b.WriteString(issue.Field)
			b.WriteString(": ")
		}
		b.WriteString(issue.Message)
	}
	return b.String()
}

// Default returns a Config with all default values.
func Default() *Config {
	return &Config{
		CommitIdentity: DefaultCommitIdentity(),
		ExportEnabled:  false,
		Process:        "",
	}
}

// Validate checks all config fields for invalid values and returns an error
// describing every problem found. This catches issues like boolean-as-string
// values, invalid URLs, and malformed field values that would silently break
// downstream systems.
func (c *Config) Validate() error {
	var issues []ValidationIssue

	// Process must be a valid process name, not a boolean string.
	if err := ValidateProcessName(c.Process); err != nil {
		issues = append(issues, ValidationIssue{
			Field:   "process",
			Value:   c.Process,
			Kind:    "invalid_value",
			Message: err.Error(),
		})
	}

	// review_roots must be absolute paths.
	if err := ValidateReviewRoots(c.ReviewRoots); err != nil {
		issues = append(issues, ValidationIssue{
			Field:   "review_roots",
			Value:   c.ReviewRoots,
			Kind:    "invalid_value",
			Message: err.Error(),
		})
	}

	// plugins_disabled must not contain empty strings.
	for i, name := range c.PluginsDisabled {
		if name == "" {
			issues = append(issues, ValidationIssue{
				Field:   fmt.Sprintf("plugins_disabled[%d]", i),
				Value:   name,
				Kind:    "invalid_value",
				Message: "empty plugin name",
			})
		}
	}

	// Plugin configs: validate each named plugin has at least one component enabled.
	for name, pc := range c.Plugins {
		if name == "" {
			issues = append(issues, ValidationIssue{
				Field:   "plugins",
				Kind:    "invalid_value",
				Message: "empty plugin name as key",
			})
			continue
		}
		for component := range pc {
			if !pluginComponentPattern.MatchString(component) {
				issues = append(issues, ValidationIssue{
					Field:   fmt.Sprintf("plugins[%q].%s", name, component),
					Value:   component,
					Kind:    "invalid_value",
					Message: "component key must match ^[a-z][a-z0-9_-]*$",
				})
			}
		}
		if !pc.AnyEnabled() {
			issues = append(issues, ValidationIssue{
				Field:   fmt.Sprintf("plugins[%q]", name),
				Value:   pc,
				Kind:    "invalid_value",
				Message: "no components enabled - remove the entry or enable at least one component",
			})
		}
	}

	if len(issues) == 0 {
		return nil
	}
	return &ValidationError{Issues: issues}
}

// ValidateProcessName returns an error when the configured process value is
// clearly the wrong type of input.
func ValidateProcessName(name string) error {
	if name == "" {
		return nil
	}
	switch name {
	case "true", "false":
		return fmt.Errorf("looks like a boolean, expected a process name string")
	default:
		return nil
	}
}

// Load reads the config from <projectRoot>/.weft/config.json.
// If the file does not exist, it returns Default() with no error.
func Load(projectRoot string) (*Config, error) {
	path := FilePath(projectRoot)
	data, exists, err := readConfigFile(projectRoot)
	if err != nil {
		return nil, err
	}
	return parseConfig(path, data, exists)
}

func readConfigFile(root string) (data []byte, exists bool, err error) {
	path := FilePath(root)
	data, err = readFileFn(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return data, true, nil
}

func parseConfig(path string, data []byte, exists bool) (*Config, error) {
	if !exists {
		return Default(), nil
	}

	cfg := Default()
	if err := decodeHostConfig(data, cfg); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field := typeErr.Field
			if field == "" {
				field = "config"
			}
			return nil, &ValidationError{
				Path: path,
				Issues: []ValidationIssue{{
					Field:   field,
					Value:   typeErr.Value,
					Kind:    "type_mismatch",
					Message: fmt.Sprintf("expected %s, got %s", typeErr.Type, typeErr.Value),
				}},
			}
		}
		return nil, err
	}

	if err := cfg.Validate(); err != nil {
		var validationErr *ValidationError
		if errors.As(err, &validationErr) {
			validationErr.Path = path
			return nil, validationErr
		}
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	return cfg, nil
}

// pruneEmptyPluginConfigs removes plugin entries that have no enabled component
// (all-false, empty, or nil). Such an entry is semantically identical to no entry
// at all: plugin activation is driven solely by the enabled (true) set via
// PluginConfig.EnabledComponents / PluginManager.ActivateFromConfig, so a false
// component has no effect. Validate, however, rejects an entry with no enabled
// component (a named plugin entry must mean "activate at least one component"), so
// persisting one would make the next Load fail — turning `weft config set
// plugins.<p>.<c> false` on a single-component entry into a documented way to make
// weft refuse to start. The empty map itself must remain non-nil: a present
// "plugins": {} is how a project tier overrides plugins enabled by the user tier.
func pruneEmptyPluginConfigs(plugins map[string]PluginConfig) map[string]PluginConfig {
	if plugins == nil {
		plugins = make(map[string]PluginConfig)
	}
	for name, pc := range plugins {
		if !pc.AnyEnabled() {
			delete(plugins, name)
		}
	}
	return plugins
}

// WriteKey persists a single generic config key into <root>/.weft/config.json,
// leaving the presence of every other key exactly as it was. The optional
// keySet lets a caller also accept plugin-contributed keys (declared by active
// plugins); omitting it means host keys only.
func WriteKey(root, key string, value any, keySet ...*KeySet) error {
	ks := firstKeySet(keySet)
	if err := validateKey(key, ks); err != nil {
		return err
	}

	dir := ConfigDir(root)
	path := filepath.Join(dir, configFileName)
	raw, err := loadRaw(path)
	if err != nil {
		return err
	}

	// The raw map must remain JSON-shaped regardless of the concrete Go type
	// supplied by a caller, both for stable output and for validation parity
	// with values read back from disk.
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var normalized any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return err
	}

	if key == "plugins" {
		// Plugins are one top-level value, not a collection of independently
		// merged components. Prune invalid disabled-only entries before final
		// validation, while preserving an explicit empty map as a tier override.
		var plugins map[string]PluginConfig
		if err := json.Unmarshal(encoded, &plugins); err == nil {
			normalized = pruneEmptyPluginConfigs(plugins)
		}
	}

	// A plugin-contributed key is not part of the typed Config (writeRawConfig's
	// whole-file validation parses only host keys), so its value is type-checked
	// here against the plugin's declaration before any byte is written.
	if spec, ok := ks.PluginSpec(key); ok {
		if err := validatePluginValue(spec, normalized); err != nil {
			return err
		}
	}
	raw[key] = normalized
	return writeRawConfig(dir, path, raw)
}

// validateKey accepts host keys always, and plugin-contributed keys when a
// KeySet declaring them is supplied. Truly-unknown keys are rejected with a
// hint listing the valid keys (host, plus declared plugin keys when present).
func validateKey(key string, ks *KeySet) error {
	if KnownKey(key) {
		return nil
	}
	if ks != nil && ks.Known(key) {
		return nil
	}
	valid := Keys()
	if ks != nil {
		valid = ks.All()
	}
	return fmt.Errorf("unknown config key %q; valid keys: %s", key, strings.Join(valid, ", "))
}

func writeRawConfig(dir, path string, raw map[string]any) error {
	// Validate the complete prospective file before creating directories or
	// writing bytes. A rejected value must leave an existing file untouched.
	validationData, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	if _, err := parseConfig(path, validationData, true); err != nil {
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(path, data, 0o644)
}

// DeleteKey removes a single generic config key from <root>/.weft/config.json,
// leaving every other key exactly as it was. It reports whether the key was
// present; removing an absent key is a successful no-op that writes nothing.
func DeleteKey(root, key string, keySet ...*KeySet) (removed bool, err error) {
	if err := validateKey(key, firstKeySet(keySet)); err != nil {
		return false, err
	}

	dir := ConfigDir(root)
	path := filepath.Join(dir, configFileName)
	raw, err := loadRaw(path)
	if err != nil {
		return false, err
	}
	if _, present := raw[key]; !present {
		return false, nil
	}

	delete(raw, key)
	if err := writeRawConfig(dir, path, raw); err != nil {
		return false, err
	}
	return true, nil
}

// TierDefinesKey reports whether the config file at
// <root>/.weft/config.json explicitly contains key. Presence, not value, is
// the answer: an explicit false, empty string, empty list, or empty object
// still defines a tier override.
func TierDefinesKey(root, key string) (bool, error) {
	path := FilePath(root)
	raw, err := loadRaw(path)
	if err != nil {
		return false, err
	}
	_, present := raw[key]
	return present, nil
}

// Resolve loads config from the appropriate tier and returns it with scope metadata.
// If projectRoot is a meaningful directory (not "" or the user's home dir) and
// contains a .weft/config.json, the project tier wins. Otherwise, falls back to the
// user tier at ~/.weft/config.json.
func Resolve(projectRoot string) (*ResolvedConfig, error) {
	return ResolveWithKeys(projectRoot, nil)
}

// ResolveWithKeys is Resolve with an optional KeySet, so declared
// plugin-contributed keys participate in the same per-key tier merge as host
// keys and their resolved values are surfaced on ResolvedConfig.PluginValues.
// A nil keySet is identical to Resolve (host keys only).
func ResolveWithKeys(projectRoot string, keySet *KeySet) (*ResolvedConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("determining home directory: %w", err)
	}

	userCfgPath := FilePath(home)
	userData, userExists, userReadErr := readConfigFile(home)

	// Determine if projectRoot points to a real project (not home, not empty).
	useProject := false
	absProject := ""
	var projectData []byte
	var projectExists bool
	if projectRoot != "" {
		var absErr error
		absProject, absErr = filepath.Abs(projectRoot)
		if absErr == nil && absProject != home {
			var projectReadErr error
			projectData, projectExists, projectReadErr = readConfigFile(absProject)
			if projectReadErr != nil {
				// Parity with the historical existence probe: paths the probe
				// rejected (e.g. .weft is a regular file -> ENOTDIR, or an
				// untraversable parent directory) fall back to the user tier
				// rather than failing Resolve. A path that probes fine but
				// cannot be read (e.g. a permission-denied config file) still
				// fails, exactly as the subsequent load always did.
				// Falling through is safe: readConfigFile reported
				// exists=false, so the user tier is used below.
				if _, statErr := os.Stat(FilePath(absProject)); statErr == nil {
					return nil, projectReadErr
				}
			}
			if projectExists {
				useProject = true
				projectRoot = absProject
			}
		}
	}

	if useProject {
		projectCfgPath := FilePath(projectRoot)
		if _, parseErr := parseConfig(projectCfgPath, projectData, projectExists); parseErr != nil {
			return nil, parseErr
		}
		if userReadErr != nil {
			return nil, userReadErr
		}
		// Every tier that can contribute a key must validate independently.
		// Silently ignoring an invalid user tier inside a project would make the
		// same file alternate between accepted and rejected by working directory.
		if _, parseErr := parseConfig(userCfgPath, userData, userExists); parseErr != nil {
			return nil, parseErr
		}
		userRaw, userRawErr := parseRaw(userData)
		if userRawErr != nil {
			return nil, userRawErr
		}
		projectRaw, projectRawErr := parseRaw(projectData)
		if projectRawErr != nil {
			return nil, projectRawErr
		}
		// Deployment mode is retired: a stale "mode" key in either tier is
		// ignored (it no longer affects component ownership, which is resolved
		// purely by source precedence). Warn once so the operator removes the
		// dead key, preferring the most-specific (project) path for the hint.
		if rawHasModeKey(projectRaw) {
			warnDeprecatedModeKey(projectCfgPath)
		} else if rawHasModeKey(userRaw) {
			warnDeprecatedModeKey(userCfgPath)
		}

		mergedRaw, keySources := mergeRawByKey(projectRaw, userRaw, keySet)
		mergedData, marshalErr := json.Marshal(mergedRaw)
		if marshalErr != nil {
			return nil, marshalErr
		}
		cfg, parseErr := parseConfig(projectCfgPath, mergedData, true)
		if parseErr != nil {
			return nil, parseErr
		}
		return &ResolvedConfig{
			Config:       cfg,
			Scope:        ScopeProject,
			ConfigPath:   projectCfgPath,
			ProjectRoot:  projectRoot,
			KeySources:   keySources,
			PluginValues: extractPluginValues(mergedRaw, keySet),
		}, nil
	}

	// User tier: ~/.weft/config.json
	if userReadErr != nil {
		return nil, userReadErr
	}
	cfg, loadErr := parseConfig(userCfgPath, userData, userExists)
	if loadErr != nil {
		return nil, loadErr
	}
	userRaw, userRawErr := parseRaw(userData)
	if userRawErr != nil {
		return nil, userRawErr
	}
	// Deployment mode is retired: a stale "mode" key is ignored. Warn once.
	if rawHasModeKey(userRaw) {
		warnDeprecatedModeKey(userCfgPath)
	}
	mergedRaw, keySources := mergeRawByKey(nil, userRaw, keySet)
	return &ResolvedConfig{
		Config:       cfg,
		Scope:        ScopeUser,
		ConfigPath:   userCfgPath,
		KeySources:   keySources,
		PluginValues: extractPluginValues(mergedRaw, keySet),
	}, nil
}

// ValidateReviewRoots returns an error if any path in roots is not absolute.
func ValidateReviewRoots(roots []string) error {
	for _, r := range roots {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("review root must be an absolute path: %q", r)
		}
	}
	return nil
}

func (pc PluginConfig) AnyEnabled() bool {
	for _, enabled := range pc {
		if enabled {
			return true
		}
	}
	return false
}

func (pc PluginConfig) EnabledComponents() []string {
	var components []string
	for component, enabled := range pc {
		if enabled {
			components = append(components, component)
		}
	}
	sort.Strings(components)
	return components
}

// Keys returns all known config key names.
func Keys() []string {
	return []string{"export.enabled", "install.auto_sync_disabled", CommitIdentityKey, "plugins", "plugins_disabled", "process", "review_roots"}
}

// mergeRawByKey merges the two tiers' raw config maps per key. Host keys are
// always merged; when a KeySet is supplied its declared plugin keys are merged
// with the identical presence-based per-key semantics — a plugin key set in the
// project tier beats the user tier exactly as a generic key does.
func mergeRawByKey(project, user map[string]any, ks *KeySet) (map[string]any, map[string]Scope) {
	merged := make(map[string]any)
	sources := make(map[string]Scope)
	keys := Keys()
	if plugins := ks.PluginKeys(); len(plugins) > 0 {
		keys = append(append([]string(nil), keys...), plugins...)
	}
	for _, key := range keys {
		// Presence, rather than the decoded value, is the override signal:
		// explicit false, "", [], and {} must all beat inherited values.
		if value, ok := project[key]; ok {
			merged[key] = value
			sources[key] = ScopeProject
			continue
		}
		if value, ok := user[key]; ok {
			merged[key] = value
			sources[key] = ScopeUser
		}
	}
	// Iterating only top-level generic keys (plus declared plugin keys)
	// intentionally merges "plugins" as one value. Deep merging could
	// reconstruct a disabled-only plugin entry, violating the invariant
	// enforced by pruneEmptyPluginConfigs.
	return merged, sources
}

// extractPluginValues collects the resolved raw JSON value of each declared
// plugin key present in the merged raw config. Host keys are excluded (they
// live on the typed Config). Returns nil when no KeySet was supplied or no
// declared key was set in any tier.
func extractPluginValues(mergedRaw map[string]any, ks *KeySet) map[string]json.RawMessage {
	var out map[string]json.RawMessage
	for _, name := range ks.PluginKeys() {
		value, ok := mergedRaw[name]
		if !ok {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			continue
		}
		if out == nil {
			out = make(map[string]json.RawMessage)
		}
		out[name] = encoded
	}
	return out
}

func loadRaw(path string) (map[string]any, error) {
	data, err := readFileFn(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return parseRaw(nil)
		}
		return nil, err
	}
	return parseRaw(data)
}

func parseRaw(data []byte) (map[string]any, error) {
	raw := make(map[string]any)
	if len(data) == 0 {
		return raw, nil
	}
	if err := jsonstrict.Decode(data, &raw, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return nil, err
	}
	return raw, nil
}

// decodeHostConfig selects supplied host-owned keys without resetting defaults.
func decodeHostConfig(raw []byte, cfg *Config) error {
	return decodeHostConfigValue(raw, reflect.ValueOf(cfg).Elem())
}

// decodeHostConfigValue applies the host-owned field selection to a struct.
func decodeHostConfigValue(raw []byte, value reflect.Value) error {
	typ := value.Type()
	names := jsonstrict.KeysOf(typ)
	object, err := jsonstrict.Object(raw, names, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	if err != nil {
		return err
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.PkgPath != "" {
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if item, ok := object[name]; ok {
			if err := jsonstrict.Decode(item, value.Field(i).Addr().Interface(), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
				// Strict conversion errors mask the scalar decoder's diagnostic.
				if name == CommitIdentityKey {
					return errCommitIdentity
				}
				var mismatch *json.UnmarshalTypeError
				if errors.As(err, &mismatch) {
					if mismatch.Field == "" {
						mismatch.Field = name
					} else {
						mismatch.Field = name + "." + mismatch.Field
					}
				}
				return err
			}
		}
	}
	return nil
}
