package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

// configKeySet discovers the active plugins and returns a KeySet that also
// accepts their declared config keys. A discovery failure degrades to
// host-keys-only (with a warning) so a broken plugin can never block a plain
// `weft config get export.enabled`.
func configKeySet(stderr io.Writer) *config.KeySet {
	discovered, err := plugin.DiscoverAllIncludingDisabled(projectRoot())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "warning: could not discover plugins for config keys: %v\n", err)
		return config.NewKeySet(nil)
	}
	return config.NewKeySet(plugin.ConfigKeySpecs(discovered))
}

// pluginValueText renders a resolved plugin-contributed config value for
// display. The value is kept as raw JSON (bool -> "true", string -> "\"x\"",
// list -> "[...]"); an unset key renders empty.
func pluginValueText(resolved *config.ResolvedConfig, key string) string {
	if resolved == nil || resolved.PluginValues == nil {
		return ""
	}
	if raw, ok := resolved.PluginValues[key]; ok {
		return string(raw)
	}
	return ""
}

// parsePluginConfigValue parses a CLI string argument into the Go value matching
// a declared plugin key's type, for the write path.
func parsePluginConfigValue(spec config.PluginKeySpec, value string) (any, error) {
	switch spec.Type {
	case config.PluginKeyBool:
		b, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("invalid boolean value %q (use true or false)", value)
		}
		return b, nil
	case config.PluginKeyString:
		return value, nil
	case config.PluginKeyStringList:
		var list []string
		if err := json.Unmarshal([]byte(value), &list); err != nil {
			return nil, invalidStringArrayError(spec.Name, value, err)
		}
		return list, nil
	default:
		return nil, fmt.Errorf("config key %q has unsupported type %q", spec.Name, spec.Type)
	}
}

// expectedStringArrayExample renders a copy-pasteable accepted JSON form for a
// string-array config value. A single bare token is quoted into a one-element
// array; anything already shaped like JSON (or empty) falls back to a
// placeholder, because wrapping a malformed array or object would advertise the
// wrong shape.
func expectedStringArrayExample(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || strings.ContainsAny(trimmed, `[]{}"`) {
		return `["<value>"]`
	}
	encoded, err := json.Marshal([]string{trimmed})
	if err != nil {
		return `["<value>"]`
	}
	return string(encoded)
}

// invalidStringArrayError is the one message for a string-array value that does
// not parse, shared by the host keys (plugins_disabled, review_roots) and the
// plugin-contributed string_list path so all three name an accepted form.
func invalidStringArrayError(key, value string, cause error) error {
	return fmt.Errorf("invalid JSON for %s (expected a JSON string array such as %s): %w", key, expectedStringArrayExample(value), cause)
}

// runConfigSetPluginKey is the dedicated write path for a plugin-contributed
// config key: parse the value by declared type, persist it, then echo the
// resolved value (and, for a --user write shadowed by the project tier, the
// disclosure note the host-key path also prints).
func runConfigSetPluginKey(spec config.PluginKeySpec, value, writeRoot, activeProjectRoot string, userTier bool, ks *config.KeySet) error {
	parsed, err := parsePluginConfigValue(spec, value)
	if err != nil {
		return err
	}
	if err := prepareProjectConfigWrite(userTier); err != nil {
		return err
	}
	if err := config.WriteKey(writeRoot, spec.Name, parsed, ks); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	writeConfigPath := config.FilePath(writeRoot)
	resolved, resolveErr := config.ResolveWithKeys(activeProjectRoot, ks)
	if resolveErr != nil {
		fmt.Printf(
			"warning: wrote %s to %s but could not determine the effective value: %v\n",
			spec.Name, writeConfigPath, resolveErr,
		)
		return nil
	}
	fmt.Printf("%s=%s\n", spec.Name, pluginValueText(resolved, spec.Name))
	if userTier && resolved.KeySources[spec.Name] == config.ScopeProject {
		fmt.Printf(
			"note: %s also sets %s; the effective value here is %s\n",
			resolved.ConfigPath, spec.Name, pluginValueText(resolved, spec.Name),
		)
	}
	return nil
}

func init() {
	rootCmd.AddCommand(configCmd)
	configCmd.AddCommand(configListCmd)
	configCmd.AddCommand(configGetCmd)
	registerReadJSONFlag(configListCmd)
	registerReadJSONFlag(configGetCmd)
	configCmd.AddCommand(configSetCmd)
	configCmd.AddCommand(configUnsetCmd)
	configSetCmd.Flags().Bool("user", false, "write to the user tier (~/.weft/config.json) instead of the project config")
	configUnsetCmd.Flags().Bool("user", false, "remove from the user tier (~/.weft/config.json) instead of the project config")
}

const configTierSemantics = `Weft has two configuration tiers: the project config at <project>/.weft/config.json and the user config at ~/.weft/config.json.

Reads resolve each key independently. A value present in the project config wins; otherwise the user value is used; otherwise the built-in default applies. Presence decides precedence, so an explicitly empty or false project value still wins over a user value.

The plugins key is one value. It is taken whole from the winning tier and is never merged plugin-by-plugin.

Config set writes the project config by default; --user writes the user config. Config unset removes a key from the selected tier so the other tier's value, or the built-in default, applies again. Config get and config list show the effective resolved values that weft itself obeys. Note: review_roots is the one exception. That readout is the configured additive list only; the effective plugin allowlist also includes the WEFT_PROJECT_ROOT path, or the plugin process's working directory when that variable is unset.`

const reviewRootsReadoutNote = "note: review_roots shows configured additions only; the effective plugin allowlist also includes the WEFT_PROJECT_ROOT path (or the plugin process's working directory when unset)"

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Manage configuration",
	Long:  "Manage weft configuration.\n\n" + configTierSemantics,
}

var pluginComponentTokenPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

var configListCmd = &cobra.Command{
	Use:   "list",
	Short: "List all configuration settings",
	Long:  "List every effective configuration value.\n\n" + configTierSemantics,
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Get and list use the shared resolver so the value displayed to an
		// operator is exactly the value consumers obey after tier precedence.
		ks := configKeySet(cmd.ErrOrStderr())
		resolved, err := config.ResolveWithKeys(projectRoot(), ks)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		out := cmd.OutOrStdout()
		if GetOutputMode(cmd) == OutputJSON {
			values := make(map[string]any)
			for _, key := range config.Keys() {
				if value, ok := configReadValue(resolved.Config, key); ok {
					values[key] = value
				}
			}
			for _, key := range ks.PluginKeys() {
				values[key] = resolved.PluginValues[key]
			}
			return writeJSON(out, values)
		}
		for _, key := range config.Keys() {
			if value, ok := configReadValue(resolved.Config, key); ok {
				if _, err := fmt.Fprintf(out, "%s=%s\n", key, configReadValueText(value)); err != nil {
					return err
				}
			}
		}
		for _, key := range ks.PluginKeys() {
			if _, err := fmt.Fprintf(out, "%s=%s\n", key, pluginValueText(resolved, key)); err != nil {
				return err
			}
		}
		return nil
	},
}

var configGetCmd = &cobra.Command{
	Use:   "get <key>",
	Short: "Get a configuration value",
	Long:  "Get one effective configuration value.\n\n" + configTierSemantics,
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		// Get and list use the shared resolver so the value displayed to an
		// operator is exactly the value consumers obey after tier precedence.
		ks := configKeySet(cmd.ErrOrStderr())
		resolved, err := config.ResolveWithKeys(projectRoot(), ks)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}
		out := cmd.OutOrStdout()
		key := args[0]
		value, ok := configReadValue(resolved.Config, key)
		switch {
		case ok:
			if key == "review_roots" {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), reviewRootsReadoutNote)
			}
		case strings.HasPrefix(key, "plugins."):
			pluginName, compName, err := parsePluginKey(key)
			if err != nil {
				return err
			}
			value = getPluginComponent(resolved.Plugins[pluginName], compName)
		default:
			if _, ok := ks.PluginSpec(key); !ok {
				return fmt.Errorf("unknown config key %q (valid keys: %s)", key, strings.Join(ks.All(), ", "))
			}
			if GetOutputMode(cmd) == OutputJSON {
				return writeJSON(out, resolved.PluginValues[key])
			}
			_, err := fmt.Fprintln(out, pluginValueText(resolved, key))
			return err
		}
		if GetOutputMode(cmd) == OutputJSON {
			return writeJSON(out, value)
		}
		_, err = fmt.Fprintln(out, configReadValueText(value))
		return err
	},
}

var configSetCmd = &cobra.Command{
	Use:   "set <key> <value>",
	Short: "Set a configuration value",
	Long:  "Set one configuration value in a selected tier.\n\n" + configTierSemantics,
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		userTier, reset, err := configTierFlag(cmd)
		defer reset()
		if err != nil {
			return err
		}

		activeProjectRoot := projectRoot()
		writeRoot, err := configWriteRoot(userTier)
		if err != nil {
			return err
		}

		// A plugin-contributed key is not part of the typed Config, so it takes a
		// dedicated write path (parse by declared type -> WriteKey -> echo the
		// resolved value) and bypasses the host-key struct machinery below.
		ks := configKeySet(cmd.ErrOrStderr())
		if spec, ok := ks.PluginSpec(args[0]); ok {
			return runConfigSetPluginKey(spec, args[1], writeRoot, activeProjectRoot, userTier, ks)
		}

		// A write loads only its target tier. Resolving here would copy values
		// inherited from the other tier into this file and silently turn them
		// into explicit overrides.
		cfg, err := config.Load(writeRoot)
		if err != nil {
			return fmt.Errorf("loading config: %w", err)
		}

		key := args[0]
		value := args[1]
		storedKey := key
		var storedValue any

		// When adding a new config key: add a case here with appropriate type
		// parsing, add the corresponding case in configGetCmd and configListCmd,
		// and add the field to Config struct + Keys(). The sync tests will catch
		// missed cases in get/set, and TestConfigList_ShowsAllKeys catches list.
		switch {
		case key == "export.enabled":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("invalid boolean value %q (use true or false)", value)
			}
			cfg.ExportEnabled = b
			storedValue = cfg.ExportEnabled
		case key == "install.auto_sync_disabled":
			b, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("invalid boolean value %q (use true or false)", value)
			}
			cfg.AutoSyncDisabled = b
			storedValue = cfg.AutoSyncDisabled
		case key == config.CommitIdentityKey:
			if _, err := config.ParseCommitIdentity(value); err != nil {
				return err
			}
			storedValue = value
		case key == "process":
			if err := config.ValidateProcessName(value); err != nil {
				return fmt.Errorf("process must be a process name, not %q: %w", value, err)
			}
			cfg.Process = value
			storedValue = cfg.Process
		case key == "review_roots":
			var roots []string
			if err := json.Unmarshal([]byte(value), &roots); err != nil {
				return invalidStringArrayError(key, value, err)
			}
			if err := config.ValidateReviewRoots(roots); err != nil {
				return err
			}
			cfg.ReviewRoots = roots
			storedValue = cfg.ReviewRoots
		case key == "plugins":
			var plugins map[string]config.PluginConfig
			if err := json.Unmarshal([]byte(value), &plugins); err != nil {
				return fmt.Errorf("invalid JSON for plugins: %w", err)
			}
			cfg.Plugins = plugins
			storedValue = cfg.Plugins
		case key == "plugins_disabled":
			var disabled []string
			if err := json.Unmarshal([]byte(value), &disabled); err != nil {
				return invalidStringArrayError(key, value, err)
			}
			cfg.PluginsDisabled = disabled
			storedValue = cfg.PluginsDisabled
		case strings.HasPrefix(key, "plugins."):
			pluginName, compName, err := parsePluginKey(key)
			if err != nil {
				return err
			}
			b, err := strconv.ParseBool(value)
			if err != nil {
				return fmt.Errorf("invalid boolean value %q (use true or false)", value)
			}
			if cfg.Plugins == nil {
				cfg.Plugins = make(map[string]config.PluginConfig)
			}
			pc := cfg.Plugins[pluginName]
			pc = setPluginComponent(pc, compName, b)
			cfg.Plugins[pluginName] = pc
			storedKey = "plugins"
			storedValue = cfg.Plugins
		default:
			return fmt.Errorf("unknown config key %q (valid keys: %s)", key, strings.Join(ks.All(), ", "))
		}

		otherTierRoot := activeProjectRoot
		if !userTier {
			otherTierRoot, err = os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("determining user config root: %w", err)
			}
		}
		otherTierDefinesPlugins := false
		if storedKey == "plugins" && !sameConfigTierRoot(writeRoot, otherTierRoot) {
			otherTierDefinesPlugins, err = config.TierDefinesKey(otherTierRoot, "plugins")
			if err != nil {
				return fmt.Errorf("checking the other config tier: %w", err)
			}
		}

		if err := prepareProjectConfigWrite(userTier); err != nil {
			return err
		}
		if err := config.WriteKey(writeRoot, storedKey, storedValue); err != nil {
			return fmt.Errorf("saving config: %w", err)
		}

		// WriteKey may canonicalize the persisted value, notably by pruning a
		// plugin entry whose last enabled component was disabled. Re-read the
		// target tier so the success line never claims the file contains a value
		// that was removed during canonicalization.
		reloadedCfg, reloadErr := config.Load(writeRoot)
		writeConfigPath := config.FilePath(writeRoot)
		if reloadErr != nil {
			// The write is already durable. A subsequent read failure cannot
			// turn that successful mutation into a failed command or invite a
			// duplicate retry.
			fmt.Printf(
				"warning: wrote %s to %s but could not reload the persisted value: %v\n",
				key,
				writeConfigPath,
				reloadErr,
			)
		} else {
			cfg = reloadedCfg
			// Print the canonicalized value from the struct, not the raw input,
			// so "config set export.enabled TRUE" prints "export.enabled=true".
			fmt.Printf("%s=%s\n", key, configValueText(cfg, key))
		}

		// Only a user-tier write can be shadowed by the project tier. Resolve
		// solely for that disclosure, and keep a refresh failure non-fatal
		// because the requested write has already succeeded.
		if userTier {
			effective, resolveErr := config.Resolve(activeProjectRoot)
			if resolveErr != nil {
				fmt.Printf(
					"warning: wrote %s to %s but could not determine the effective value: %v\n",
					key,
					writeConfigPath,
					resolveErr,
				)
			} else if effective.KeySources[storedKey] == config.ScopeProject {
				fmt.Printf(
					"note: %s also sets %s; the effective value here is %s\n",
					effective.ConfigPath,
					storedKey,
					configValueText(effective.Config, key),
				)
			}
		}
		if storedKey == "plugins" && otherTierDefinesPlugins {
			otherConfigPath := config.FilePath(otherTierRoot)
			fmt.Printf(
				"note: plugins is replaced wholesale across project and user tiers, not merged per plugin; entries from %s do not combine with this value\n",
				otherConfigPath,
			)
		}
		return nil
	},
}

var configUnsetCmd = &cobra.Command{
	Use:   "unset <key>",
	Short: "Remove a configuration value so the inherited tier applies",
	Long:  "Remove one configuration value from a selected tier so resolution can fall back to the other tier or the built-in default.\n\n" + configTierSemantics,
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		userTier, reset, err := configTierFlag(cmd)
		defer reset()
		if err != nil {
			return err
		}

		// Validate the key before resolving a write root, so a rejected key
		// fails on the key and cannot report an unrelated home-directory error.
		key := args[0]
		if strings.HasPrefix(key, "plugins.") {
			return fmt.Errorf(
				"plugins is stored as one value and is never merged per component, so %q cannot be individually unset; use `weft config set %s false` to disable it in this tier, or `weft config unset plugins` to drop this tier's whole plugins value and inherit the other tier's",
				key,
				key,
			)
		}
		ks := configKeySet(cmd.ErrOrStderr())
		if !ks.Known(key) {
			return fmt.Errorf("unknown config key %q (valid keys: %s)", key, strings.Join(ks.All(), ", "))
		}
		_, isPluginKey := ks.PluginSpec(key)

		writeRoot, err := configWriteRoot(userTier)
		if err != nil {
			return err
		}

		removed, err := config.DeleteKey(writeRoot, key, ks)
		if err != nil {
			return err
		}

		writeConfigPath := config.FilePath(writeRoot)
		if !removed {
			fmt.Printf("note: %s was not set in %s\n", key, writeConfigPath)
		}

		resolved, resolveErr := config.ResolveWithKeys(projectRoot(), ks)
		if resolveErr != nil {
			fmt.Printf(
				"warning: unset %s in %s but could not determine the effective value: %v\n",
				key,
				writeConfigPath,
				resolveErr,
			)
			return nil
		}

		if isPluginKey {
			fmt.Printf("%s=%s\n", key, pluginValueText(resolved, key))
		} else {
			fmt.Printf("%s=%s\n", key, configValueText(resolved.Config, key))
		}
		switch resolved.KeySources[key] {
		case config.ScopeUser:
			// Resolve already succeeded, so the home lookup it performs cannot
			// fail here; name the tier rather than a guessed path if it somehow
			// does, instead of printing a path rooted at "".
			source := "the user config"
			if home, homeErr := os.UserHomeDir(); homeErr == nil {
				source = config.FilePath(home)
			}
			fmt.Printf("note: %s now resolves from %s\n", key, source)
		case config.ScopeProject:
			fmt.Printf("note: %s now resolves from %s\n", key, resolved.ConfigPath)
		default:
			fmt.Printf("note: %s is not set in either tier; the built-in default applies\n", key)
		}
		return nil
	},
}

// configTierFlag reads --user from cmd and returns a reset func. Cobra command
// objects can be executed more than once by tests and embedded callers; the flag
// must be reset after every invocation so one explicit --user write cannot
// redirect a later plain command.
func configTierFlag(cmd *cobra.Command) (userTier bool, reset func(), err error) {
	reset = func() {}
	userTier, err = cmd.Flags().GetBool("user")
	if err != nil {
		return false, reset, fmt.Errorf("reading --user flag: %w", err)
	}
	userFlag := cmd.Flags().Lookup("user")
	if userFlag == nil {
		return false, reset, fmt.Errorf("reading --user flag: flag is not registered")
	}
	reset = func() {
		_ = userFlag.Value.Set(userFlag.DefValue)
		userFlag.Changed = false
	}
	return userTier, reset, nil
}

// configWriteRoot chooses the destination from the explicit flag alone. Looking
// at which tier already defines a key would make an identical command write
// different files on different machines based on invisible prior state.
func configWriteRoot(userTier bool) (string, error) {
	if !userTier {
		root := projectRoot()
		return root, requireProjectRoot(root)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determining user config root: %w", err)
	}
	return home, nil
}

func prepareProjectConfigWrite(userTier bool) error {
	if userTier {
		return nil
	}
	return boundProject().prepareWrite()
}

func sameConfigTierRoot(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	return errA == nil && errB == nil && absA == absB
}

func configReadValue(cfg *config.Config, key string) (any, bool) {
	switch key {
	case "export.enabled":
		return cfg.ExportEnabled, true
	case "install.auto_sync_disabled":
		return cfg.AutoSyncDisabled, true
	case config.CommitIdentityKey:
		return cfg.CommitIdentity.String(), true
	case "process":
		return cfg.Process, true
	case "review_roots":
		return cfg.ReviewRoots, true
	case "plugins":
		return cfg.Plugins, true
	case "plugins_disabled":
		return cfg.PluginsDisabled, true
	default:
		return nil, false
	}
}

func configReadValueText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	raw, _ := json.Marshal(value)
	return string(raw)
}

func configValueText(cfg *config.Config, key string) string {
	if value, ok := configReadValue(cfg, key); ok {
		return configReadValueText(value)
	}
	if strings.HasPrefix(key, "plugins.") {
		pluginName, compName, err := parsePluginKey(key)
		if err != nil {
			return "false"
		}
		return strconv.FormatBool(getPluginComponent(cfg.Plugins[pluginName], compName))
	}
	return ""
}

// parsePluginKey parses a dotted key like "plugins.example-cloud.gates" into
// (pluginName, componentName) or returns an error.
func parsePluginKey(key string) (string, string, error) {
	parts := strings.SplitN(key, ".", 3)
	if len(parts) != 3 || parts[0] != "plugins" {
		return "", "", fmt.Errorf("invalid plugin key %q: expected plugins.<name>.<component>", key)
	}
	comp := parts[2]
	if !pluginComponentTokenPattern.MatchString(comp) {
		return "", "", fmt.Errorf("invalid plugin component %q: must match ^[a-z][a-z0-9_-]*$", comp)
	}
	return parts[1], comp, nil
}

// getPluginComponent returns the boolean value for the named component.
func getPluginComponent(pc config.PluginConfig, comp string) bool {
	return pc[comp]
}

// setPluginComponent sets the boolean value for the named component.
func setPluginComponent(pc config.PluginConfig, comp string, val bool) config.PluginConfig {
	if pc == nil {
		pc = make(config.PluginConfig)
	}
	pc[comp] = val
	return pc
}
