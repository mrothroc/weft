package plugin

import (
	"log/slog"
	"os"
	"runtime"
	"strings"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// canonicalEnvKey normalises an environment variable key for comparison. On
// Windows environment variable names are case-insensitive (PATH == Path ==
// path), so an exact-string match would let a credential like "weft_api_token"
// slip past an allowlist/strip keyed on "WEFT_API_TOKEN", and would drop a
// "Path" entry that PATH was meant to allow. On POSIX keys are case-sensitive
// and the value is returned unchanged.
func canonicalEnvKey(key string) string {
	if runtime.GOOS == "windows" {
		return strings.ToUpper(key)
	}
	return key
}

// PluginEnvMode selects how the host constructs the OS environment of a spawned
// stdio plugin subprocess.
//
//   - EnvModeEnforce (default): the child env is built from
//     PluginEnvAllowlist ∩ host env plus the host-injected keys (neutral
//     contract + declared credentials). Non-allowlisted, non-injected ambient
//     vars are dropped, fail-closed.
//   - EnvModeObserve: opt-in escape hatch via WEFT_PLUGIN_ENV_MODE=observe.
//     The child inherits the full host os.Environ() exactly as before. The host
//     additionally logs which ambient vars WOULD be dropped under enforcement.
//     Behaviour-neutral for operators that need temporary back-compat.
//
// The mode is resolved from the WEFT_PLUGIN_ENV_MODE host env var. It is read by
// the HOST process only; the plugin binary never sees it.
type PluginEnvMode int

const (
	// EnvModeEnforce is the default: fail-closed, dropping non-allowlisted
	// ambient env from the child.
	EnvModeEnforce PluginEnvMode = iota
	// EnvModeObserve is opt-in via WEFT_PLUGIN_ENV_MODE=observe: a
	// non-enforcing back-compat escape hatch.
	EnvModeObserve
)

// envModeVar is the host env var that selects the plugin env mode.
const envModeVar = "WEFT_PLUGIN_ENV_MODE"

func (m PluginEnvMode) String() string {
	switch m {
	case EnvModeEnforce:
		return "enforce"
	default:
		return "observe"
	}
}

// PluginEnvAllowlist is the explicit set of generic infrastructure environment
// keys a plugin subprocess is permitted to inherit from the host's ambient
// environment under EnvModeEnforce. It contains NO credential keys and NO
// host-injected neutral keys (WEFT_PROJECT_ROOT/WEFT_DB/WEFT_PLUGIN_CONFIG/WEFT_WORKSPACE) —
// those reach the plugin only via explicit injection (SetEnv), never via
// ambient inheritance. Keep this list sorted for deterministic audit output.
//
// Credentials are deliberately absent: a plugin that does not declare
// consumes_credentials must never receive operator tokens, and even one that
// does receives them via explicit injection, not ambient inheritance.
//
// WEFT_NO_KEYCHAIN is a non-secret boolean that tells a plugin to keep its
// session in a file-backed store instead of the OS keychain. It must be
// inheritable because the hosts that need it have no keychain session (an SSH
// login to a macOS machine, a CI container). There, keychain calls fail or
// block, and a plugin that cannot see the switch has no other way to avoid them.
var PluginEnvAllowlist = []string{
	"HOME",       // ~/.weft fallback DB path, Go caches, user config
	"LANG",       // locale
	"LC_ALL",     // locale override
	"LC_CTYPE",   // locale character classification
	"PATH",       // binary resolution / plugins that shell out
	"SYSTEMROOT", // Windows: required by many syscalls
	"TEMP",       // Windows temp dir
	"TMP",        // Windows temp dir
	"TMPDIR",     // POSIX temp dir
	"TZ",         // timezone

	"USERPROFILE", // Windows home

	runtimepath.AuthorityEnv,    // persistent authority locator for plugins re-executing host enrollment
	"WEFT_BUNDLED_PLUGIN_CACHE", // non-secret materialization path
	"WEFT_GATE_SCRIPT_ROOT",     // operator-configured execution root; never a credential
	"WEFT_HEARTBEAT_INTERVAL",   // host heartbeat tuning (documented contract)
	"WEFT_HEARTBEAT_MAX_MISSES", // host heartbeat tuning (documented contract)
	"WEFT_LOG_FILE",             // plugin honours host log file
	"WEFT_LOG_LEVEL",            // plugin honours host log level
	"WEFT_NO_KEYCHAIN",          // headless switch: file-backed plugin session store; never a credential
	"WEFT_REVIEW_MAX_BYTES",     // non-secret code-review in-memory size limit override (documented operator contract)
	"WEFT_RUNTIME_DIR",          // non-secret worker pool path
}

// PluginEnvAllowlistSet is the set form of PluginEnvAllowlist for O(1) lookup.
var PluginEnvAllowlistSet = func() map[string]bool {
	m := make(map[string]bool, len(PluginEnvAllowlist))
	for _, k := range PluginEnvAllowlist {
		m[k] = true
	}
	return m
}()

// ResolvePluginEnvMode reads WEFT_PLUGIN_ENV_MODE and returns the selected mode.
// Empty or unrecognised values default to EnvModeEnforce; only the explicit
// value "observe" selects EnvModeObserve. It uses os.Getenv via the package
// indirection so tests can override it.
func ResolvePluginEnvMode() PluginEnvMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(envModeVar))) {
	case "observe":
		return EnvModeObserve
	case "", "enforce":
		return EnvModeEnforce
	default:
		// Do not log the raw value (avoid echoing operator input into logs);
		// the supported values are fixed and documented.
		slog.Warn("unrecognised " + envModeVar + " value; defaulting to enforce (supported: observe, enforce)")
		return EnvModeEnforce
	}
}

// filterEnvByAllowlist splits a "KEY=VALUE" env slice into the entries whose key
// is in allow (kept, full KEY=VALUE entries) and the key names that are NOT in
// allow (dropped, key names only — never values). Malformed entries without an
// '=' are discarded silently and not reported as a dropped key.
func filterEnvByAllowlist(env []string, allow map[string]bool) (kept []string, dropped []string) {
	for _, kv := range env {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue // malformed or empty key; drop silently
		}
		key := kv[:i]
		if allow[canonicalEnvKey(key)] {
			kept = append(kept, kv)
		} else {
			dropped = append(dropped, key)
		}
	}
	return kept, dropped
}

// auditPluginEnv emits a single structured audit record for a plugin spawn. It
// logs KEY NAMES ONLY — never values — so secrets are never written to logs.
// In observe mode `dropped` enumerates the keys that WOULD be removed under
// enforcement; in enforce mode it enumerates the keys that WERE removed.
func auditPluginEnv(pluginName string, mode PluginEnvMode, kept, dropped []string) {
	if len(dropped) == 0 {
		// Nothing notable to audit; keep logs quiet for clean environments.
		return
	}
	droppedKey := "would_drop"
	if mode == EnvModeEnforce {
		droppedKey = "dropped"
	}
	slog.Info("plugin env audit",
		slog.String("plugin", pluginName),
		slog.String("mode", mode.String()),
		slog.Any("allowlisted", envKeysOnly(kept)),
		slog.Any(droppedKey, dropped),
	)
}

// envKeysOnly returns the key names of a "KEY=VALUE" slice (no values).
func envKeysOnly(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i > 0 {
			out = append(out, kv[:i])
		}
	}
	return out
}
