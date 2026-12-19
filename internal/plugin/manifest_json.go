package plugin

import (
	"encoding/json"
	"fmt"
	coreplugin "wefthq.dev/weft/core/plugin"
)

// PackageManifest represents a parsed plugin.json file as defined in
// specs/plugin/package-format.md. It extends the YAML manifest with
// platform-specific binary selection, hooks, skills, and agents.
type PackageManifest struct {
	Name         string                   `json:"name"`
	Version      string                   `json:"version"`
	Description  string                   `json:"description,omitempty"`
	Author       string                   `json:"author,omitempty"`
	License      string                   `json:"license,omitempty"`
	Transport    string                   `json:"transport,omitempty"`
	EntryPoint   string                   `json:"entry_point"`
	Platforms    map[string]PlatformEntry `json:"platforms,omitempty"`
	Dependencies []Dependency             `json:"dependencies,omitempty"`
	Tools        []ToolDecl               `json:"tools,omitempty"`
	Credentials  []Credential             `json:"credentials,omitempty"`
	Auth         *AuthConfig              `json:"auth,omitempty"`
	Components   ComponentMap             `json:"components"`
	Hooks        *Hooks                   `json:"hooks,omitempty"`
	// Skills holds the legacy top-level capability tags. The field is
	// reserved for future use as routing/discovery tags. To declare
	// AI-client-facing skill assets installed by `weft install` use
	// `bundle.skills` instead. See specs/plugin/package-format.md.
	Skills []Skill     `json:"skills,omitempty"`
	Agents []AgentDecl `json:"agents,omitempty"`
	// Bundle declares plugin assets that flow through the install
	// pipeline (workflows, gates, executors, docs, AI-client skills,
	// slash commands, MCP tools, entities). Mirrors the YAML manifest's
	// `bundle:` block.
	Bundle *Bundle `json:"bundle,omitempty"`

	// ConsumesCredentials gates whether the loader passes operator auth
	// credentials (WEFT_API_TOKEN, WEFT_AUTH_TOKEN, WEFT_REFRESH_TOKEN,
	// WEFT_API_KEY, WEFT_TENANT_ID) into the plugin's process environment.
	// Default (false / not declared) means the loader explicitly removes
	// those keys from the inherited environment, enforcing least privilege.
	// Plugins that legitimately need to call a remote backend on the operator's
	// behalf (e.g., a cloud storage plugin) must set this to true.
	ConsumesCredentials bool `json:"consumes_credentials,omitempty"`

	// ConsumesLocalStore declares that this storage provider uses a local,
	// on-disk backing file whose existence the host can check before a read.
	// Default (false / not declared) means the host treats the provider as
	// not locally backed and skips the local-file absence guard. Unknown and
	// third-party providers must opt in before local absence can refuse reads.
	ConsumesLocalStore bool `json:"consumes_local_store,omitempty"`

	// ConsumesLoginName opts a stdio plugin into nonempty host USER and LOGNAME values.
	ConsumesLoginName bool `json:"consumes_login_name,omitempty"`

	// ConfigKeys declares operator-settable, tier-merged, plugin-forwarded
	// config keys (mirrors the YAML manifest's config_keys block).
	ConfigKeys []ConfigKeyDecl `json:"config_keys,omitempty"`
}

// PlatformEntry specifies a platform-specific binary path.
type PlatformEntry struct {
	BinaryPath string `json:"binary_path"`
}

// ToolDecl declares an MCP tool exposed by the plugin.
type ToolDecl struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Actions     []string `json:"actions"`
	Schema      string   `json:"schema,omitempty"`
}

// Hooks declares a plugin's lifecycle NOTICES. Each field, when present,
// is a message the host prints after the corresponding lifecycle event.
// This carries no executable content by design — see Hook. Fields are typed
// (rather than a map) so the manifest surface matches the schema's fixed
// {post_install, pre_uninstall, post_update} keys exactly. Tags cover both
// manifest formats: plugin.json (json) and plugin.yaml (yaml).
type Hooks struct {
	PostInstall  *Hook `json:"post_install,omitempty" yaml:"post_install,omitempty"`
	PreUninstall *Hook `json:"pre_uninstall,omitempty" yaml:"pre_uninstall,omitempty"`
	PostUpdate   *Hook `json:"post_update,omitempty" yaml:"post_update,omitempty"`
}

// Hook is a declarative lifecycle NOTICE, not an executable command.
//
// It carries a Message the host prints after the relevant lifecycle event and
// an optional DocsURL — nothing declared here is ever executed. This is a
// deliberate departure from the original {command, timeout} shape: weft plugins
// are fetched from a public registry, so an executable post-install hook would
// be an arbitrary-code-execution (npm-postinstall-style) supply-chain vector.
// A "next steps" message is genuine, non-derivable information the host cannot
// invent (e.g. "run 'weft auth login' to finish setup", where auth login is
// provided BY the just-installed plugin); asset re-sync, by contrast, is
// host-inferred and is handled separately, never through a hook.
type Hook struct {
	Message string `json:"message" yaml:"message"`
	DocsURL string `json:"docs_url,omitempty" yaml:"docs_url,omitempty"`
}

// Skill declares a capability tag for discovery and routing.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// AgentDecl declares an agent definition provided by the plugin.
type AgentDecl struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Engine      string   `json:"engine,omitempty"`
	Skills      []string `json:"skills,omitempty"`
}

// ParsePackageManifest parses plugin.json bytes into a PackageManifest and
// validates required fields per the package-format.md specification.
func ParsePackageManifest(data []byte) (*PackageManifest, error) {
	var pm PackageManifest
	if err := json.Unmarshal(data, &pm); err != nil {
		return nil, fmt.Errorf("parsing plugin.json: %w", err)
	}
	if err := pm.validate(); err != nil {
		return nil, err
	}
	return &pm, nil
}

func (pm *PackageManifest) validate() error {
	if pm.Name == "" {
		return fmt.Errorf("plugin.json: name is required")
	}
	if !namePattern.MatchString(pm.Name) {
		return fmt.Errorf("plugin.json: name %q must match pattern ^[a-z0-9-]+$", pm.Name)
	}
	if pm.Version == "" {
		return fmt.Errorf("plugin.json: version is required")
	}
	if pm.EntryPoint == "" {
		return fmt.Errorf("plugin.json: entry_point is required")
	}
	// Default transport to stdio if omitted.
	if pm.Transport == "" {
		pm.Transport = "stdio"
	}
	if pm.Transport != "stdio" && pm.Transport != "http" {
		return fmt.Errorf("plugin.json: transport must be \"stdio\" or \"http\", got %q", pm.Transport)
	}
	if !pm.Components.HasAny() && pm.Bundle == nil {
		return fmt.Errorf("plugin.json: at least one component or bundle must be declared")
	}
	if err := coreplugin.ValidateDelegatedGateMethods(pm.Components, pm.Transport); err != nil {
		return err
	}
	if err := coreplugin.ValidatePlacementCapabilities(pm.Components, pm.Transport); err != nil {
		return err
	}
	// Validate platform keys.
	for key, entry := range pm.Platforms {
		if entry.BinaryPath == "" {
			return fmt.Errorf("plugin.json: platforms[%q].binary_path is required", key)
		}
	}
	// Validate bundle declarations using the shared helper so YAML and
	// JSON parsers cannot drift on field rules.
	if err := validateBundle("plugin.json", pm.Name, pm.Bundle, pm.Components); err != nil {
		return err
	}
	if err := validateHooks("plugin.json", pm.Hooks); err != nil {
		return err
	}
	if err := validateConfigKeys("plugin.json", pm.ConfigKeys); err != nil {
		return err
	}
	// Validate credential declarations.
	seen := make(map[string]bool)
	for i, cred := range pm.Credentials {
		if cred.Name == "" {
			return fmt.Errorf("plugin.json: credentials[%d].name is required", i)
		}
		if cred.EnvVar == "" {
			return fmt.Errorf("plugin.json: credentials[%d].env_var is required", i)
		}
		if !envVarPattern.MatchString(cred.EnvVar) {
			return fmt.Errorf("plugin.json: credentials[%d].env_var %q must match ^[A-Z][A-Z0-9_]*$", i, cred.EnvVar)
		}
		if seen[cred.Name] {
			return fmt.Errorf("plugin.json: duplicate credential name %q", cred.Name)
		}
		seen[cred.Name] = true
	}
	return nil
}

// ToManifest converts a PackageManifest to the internal Manifest type used by
// the plugin manager. This allows plugin.json manifests to flow through the
// same Load/Activate pipeline as plugin.yaml manifests.
func (pm *PackageManifest) ToManifest() *Manifest {
	m := &Manifest{
		Name:                pm.Name,
		Version:             pm.Version,
		Description:         pm.Description,
		Author:              pm.Author,
		License:             pm.License,
		Transport:           pm.Transport,
		Credentials:         pm.Credentials,
		Dependencies:        pm.Dependencies,
		Components:          pm.Components,
		Bundle:              pm.Bundle,
		Hooks:               pm.Hooks,
		ConsumesCredentials: pm.ConsumesCredentials,
		ConsumesLocalStore:  pm.ConsumesLocalStore,
		ConsumesLoginName:   pm.ConsumesLoginName,
		ConfigKeys:          pm.ConfigKeys,
	}
	// Map entry_point to the appropriate Manifest field based on transport.
	if pm.Transport == "http" {
		m.Endpoint = pm.EntryPoint
	} else {
		m.Binary = pm.EntryPoint
	}
	if pm.Auth != nil {
		m.Auth = pm.Auth
	}
	return m
}
