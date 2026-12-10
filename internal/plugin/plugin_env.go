package plugin

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/workspacebinding"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// StoreAbsentReadsEnvKey is a reserved host boot-policy key.
// See docs/plugins/environment-and-transport.md.
const StoreAbsentReadsEnvKey = "WEFT_STORE_ABSENT_READS"

// NeutralEnvKeys is the complete, fixed set of neutral environment keys the
// host passes to every stdio plugin process, regardless of its manifest
// declarations. These are generic infrastructure keys, not domain vocabulary.
//
// WEFT_PROJECT_ROOT - absolute path to the operator's project/checkout root.
// WEFT_DB - host-resolved SQLite store path for the SDLC/project store (for the
// bundled weft-local plugin, sdlc.db). The host injects the SAME value into every
// spawned plugin; the plugin opens it directly without re-deriving it. It is NOT
// a universal database shared by all weft stores: other bounded contexts own
// their own files (core's quest store beside this path, its daemon store under
// the project root's .weft). See internal/storepaths for the host-side resolution.
// WEFT_PLUGIN_CONFIG - JSON-encoded plugin config blob (may be empty string
// when the plugin declares no config).
//
// WEFT_WORKSPACE - opaque host workspace name resolved at attachment; empty
// when unbound. Recovery reuses this snapshot without reading bindings.
//
// StoreAbsentReadsEnvKey - reserved host boot policy; see
// docs/plugins/environment-and-transport.md for the contract.
//
// AdhocIssuerInspectionEnv - reserved verification-only startup posture; empty
// for ordinary startup, set explicitly only by issuer inspection composition.
//
// No other keys are part of the neutral contract. Credential env vars are
// plugin-declared via ConsumesCredentials in the manifest and supplied by the
// caller as credentialEnv; they are not listed here.
var NeutralEnvKeys = []string{
	"WEFT_PROJECT_ROOT",
	"WEFT_DB",
	"WEFT_PLUGIN_CONFIG",
	"WEFT_WORKSPACE",
	StoreAbsentReadsEnvKey,
	AdhocIssuerInspectionEnv,
}

// CredentialEnvKeys returns a private copy of the shared declaration-gated
// credential inventory, including executor task credentials.
func CredentialEnvKeys() []string { return coreplugin.CredentialEnvKeys() }

// PluginEnvironment holds the resolved neutral environment for a spawned
// plugin process. It is the single source of truth for which env keys the host
// injects into any plugin.
type PluginEnvironment struct {
	// Env is the set of key-value pairs to inject into the child process env.
	Env map[string]string
	// BlockedEnv is the set of key names to strip from the inherited
	// os.Environ() snapshot before the child process starts. Used to enforce
	// least-privilege scoping: credential keys are added here for plugins that
	// do not declare ConsumesCredentials.
	BlockedEnv []string
}

// EnvSetter is the minimal interface for applying env changes to a transport
// before it spawns a child process. *StdioTransport satisfies it.
type EnvSetter interface {
	SetEnv(key, value string)
	UnsetEnv(key string)
}

// BuildPluginEnvironment constructs the neutral environment contract for a
// plugin process. It:
//   - always injects every NeutralEnvKeys entry
//     (empty values are still injected so the plugin knows the key is set)
//   - passes credentialEnv entries only when manifest.ConsumesCredentials is
//     true; for all other plugins it adds credentialKeys to BlockedEnv so they
//     are stripped from the inherited os.Environ() copy
//
// projectRoot: absolute path to the operator's project root (may be "")
// dbPath: the context-scoped SQLite store path exposed to the plugin as WEFT_DB
//
//	(for weft-local, the SDLC/project store); resolved by the host (may be "")
//
// pluginConfigJSON: JSON-encoded ConfigSnapshot; may be "" when no config
// credentialEnv: map of credential key to current value (from os.Getenv)
// credentialKeys: the closed set of credential env-var names to consider
// manifest: plugin manifest; nil is treated as ConsumesCredentials=false
func BuildPluginEnvironment(
	projectRoot string,
	dbPath string,
	pluginConfigJSON string,
	credentialEnv map[string]string,
	credentialKeys []string,
	manifest *Manifest,
) PluginEnvironment {
	// NeutralEnvKeys is the authoritative list of keys set here.
	// Keep the map keys in sync with NeutralEnvKeys if either changes.
	env := map[string]string{
		"WEFT_PROJECT_ROOT":      projectRoot,
		"WEFT_DB":                dbPath,
		"WEFT_PLUGIN_CONFIG":     pluginConfigJSON,
		"WEFT_WORKSPACE":         "",
		StoreAbsentReadsEnvKey:   "0",
		AdhocIssuerInspectionEnv: "",
	}

	consumesCredentials := manifest != nil && manifest.ConsumesCredentials
	var blocked []string

	for _, k := range credentialKeys {
		if consumesCredentials {
			if v, ok := credentialEnv[k]; ok && v != "" {
				env[k] = v
			}
		} else {
			blocked = append(blocked, k)
		}
	}

	return PluginEnvironment{
		Env:        env,
		BlockedEnv: blocked,
	}
}

// AttachPluginEnvironment attaches the host/plugin environment contract to
// every discovered plugin before PluginManager.Load creates transports.
func AttachPluginEnvironment(discovered []DiscoveredPlugin, dbPath, projectRoot string, configSnapshot coreplugin.ConfigSnapshot) ([]DiscoveredPlugin, error) {
	if _, err := redaction.Environment(os.Environ()); err != nil {
		return nil, err
	}
	// Plugins receive configuration via WEFT_PLUGIN_CONFIG (a core/plugin
	// ConfigSnapshot) - that is the contract. WEFT_PROJECT_ROOT is a
	// process-level convenience kept out of the snapshot.
	//
	// Legacy per-key config env vars (WEFT_API_URL, WEFT_REVIEW_ROOTS,
	// WEB_APP_URL, WEFT_WORKER_API_URL, WEFT_AUTH_TOKEN_PATH) are no longer forwarded:
	// plugins that need those values read them from the snapshot.
	//
	// Credential env vars (WEFT_API_TOKEN et al.) are passed only to plugins
	// that declare consumes_credentials=true. For all other plugins, the
	// loader explicitly strips the same keys from the inherited parent
	// environment, so a plugin without the declaration cannot observe the
	// operator's tokens via os.Environ() inheritance in the stdio transport.
	if token, present := os.LookupEnv(coreplugin.TaskTokenEnvKey); present {
		if err := coreplugin.ValidateTaskToken(token, "environment"); err != nil {
			return nil, err
		}
	}
	credentialEnv := make(map[string]string)
	for _, key := range coreplugin.CredentialEnvKeys() {
		if value := os.Getenv(key); value != "" {
			credentialEnv[key] = value
		}
	}
	pluginConfigJSON := ""
	if snapshotJSON, err := json.Marshal(configSnapshot); err != nil {
		slog.Warn("failed to marshal plugin config snapshot", "error", err)
	} else {
		pluginConfigJSON = string(snapshotJSON)
	}

	for i := range discovered {
		if discovered[i].Env == nil {
			discovered[i].Env = make(map[string]string)
		}
		pluginEnv := BuildPluginEnvironment(projectRoot, dbPath, pluginConfigJSON, credentialEnv, coreplugin.CredentialEnvKeys(), discovered[i].Manifest)
		for k, v := range pluginEnv.Env {
			discovered[i].Env[k] = v
		}
		discovered[i].BlockedEnv = appendUniqueStrings(discovered[i].BlockedEnv, pluginEnv.BlockedEnv...)
		for _, key := range coreplugin.LeaseRootEnvKeys {
			discovered[i].Env[key] = ""
		}
	}
	directory := projectRoot
	AttachAdhocReferenceEnvironment(discovered)
	if !hostPersistent.Load() {
		var err error
		directory, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("workspace context directory: %w", err)
		}
	}
	return AttachWorkspaceEnvironment(discovered, directory)
}

// AttachWorkspaceEnvironment resolves once before loading any plugins. Every
// process receives an explicit value; ambient values cannot override unbound.
// Existing transports replay this value on recovery without consulting disk.
func AttachWorkspaceEnvironment(discovered []DiscoveredPlugin, directory string) ([]DiscoveredPlugin, error) {
	name, err := workspacebinding.Resolve(directory)
	if err != nil {
		return nil, fmt.Errorf("attaching workspace bindings: %w", err)
	}
	for i := range discovered {
		if discovered[i].Env == nil {
			discovered[i].Env = make(map[string]string)
		}
		discovered[i].Env["WEFT_WORKSPACE"] = name
	}
	return discovered, nil
}

// ApplyToTransport applies the PluginEnvironment to an EnvSetter before
// Start() is called. SetEnv is called for each entry in Env; UnsetEnv is called
// for each entry in BlockedEnv.
func (pe PluginEnvironment) ApplyToTransport(t EnvSetter) {
	for k, v := range pe.Env {
		t.SetEnv(k, v)
	}
	for _, k := range pe.BlockedEnv {
		t.UnsetEnv(k)
	}
}

func appendUniqueStrings(existing []string, values ...string) []string {
	seen := make(map[string]bool, len(existing))
	for _, v := range existing {
		seen[v] = true
	}
	for _, v := range values {
		if seen[v] {
			continue
		}
		seen[v] = true
		existing = append(existing, v)
	}
	return existing
}
