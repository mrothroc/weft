package plugin

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var namePattern = regexp.MustCompile(`^[a-z0-9-]+$`)
var actionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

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
	Tools        []ToolDecl   `yaml:"tools"`
	Components   ComponentMap `yaml:"components"`
}

// ToolDecl declares a tool exposed by the plugin.
type ToolDecl struct {
	Name        string   `yaml:"name"`
	Description string   `yaml:"description"`
	Actions     []string `yaml:"actions"`
	Schema      string   `yaml:"schema"`
}

// Credential declares a credential that a plugin requires or can use.
type Credential struct {
	Name        string `yaml:"name"`        // Unique name, e.g. "api-token".
	Description string `yaml:"description"` // Human-readable purpose.
	EnvVar      string `yaml:"env_var"`     // Environment variable name.
	Required    bool   `yaml:"required"`    // If true, plugin fails to start without it.
}

var envVarPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// Component represents a plugin component declaration.
type Component struct {
	DelegatedGateMethods []DelegatedGateMethod  `yaml:"delegated_gate_methods,omitempty" json:"delegated_gate_methods,omitempty"`
	Enabled              bool                   `yaml:"enabled" json:"enabled"`
	ProtocolOnly         bool                   `yaml:"protocol_only,omitempty" json:"protocol_only,omitempty"`
	ActivateWhen         map[string]interface{} `yaml:"activate_when,omitempty" json:"activate_when,omitempty"`
	HandlesGateTypes     []string               `yaml:"handles_gate_types,omitempty" json:"handles_gate_types,omitempty"`
	Capabilities         []CapabilityDecl       `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Config               map[string]interface{} `yaml:"config,omitempty" json:"config,omitempty"`
}

type CapabilityDecl struct {
	Composable bool   `yaml:"composable,omitempty" json:"composable,omitempty"`
	Name       string `yaml:"name" json:"name"`
	Category   string `yaml:"category" json:"category"`
	Trust      string `yaml:"trust" json:"trust"`
	Label      string `yaml:"label" json:"label"`
}

// Dependency represents a required plugin dependency.
type Dependency struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

// EnabledComponents returns the names of enabled components.
func (m *Manifest) EnabledComponents() []string {
	return m.Components.EnabledNames()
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
	if !m.Components.HasAny() {
		return fmt.Errorf("plugin manifest: at least one component must be declared")
	}
	if err := ValidateDelegatedGateMethods(m.Components, m.Transport); err != nil {
		return err
	}
	if err := ValidatePlacementCapabilities(m.Components, m.Transport); err != nil {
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
	// Validate tool declarations.
	if err := m.validateTools(); err != nil {
		return err
	}
	return nil
}

func (m *Manifest) validateTools() error {
	seenTools := make(map[string]bool)
	for i, tool := range m.Tools {
		if tool.Name == "" {
			return fmt.Errorf("plugin manifest: tools[%d].name is required", i)
		}
		if !namePattern.MatchString(tool.Name) {
			return fmt.Errorf("plugin manifest: tools[%d].name %q must match pattern ^[a-z0-9-]+$", i, tool.Name)
		}
		if seenTools[tool.Name] {
			return fmt.Errorf("plugin manifest: duplicate tool name %q", tool.Name)
		}
		seenTools[tool.Name] = true
		if len(tool.Actions) == 0 {
			return fmt.Errorf("plugin manifest: tools[%d] %q must have at least one action", i, tool.Name)
		}
		seenActions := make(map[string]bool)
		for j, action := range tool.Actions {
			if action == "" {
				return fmt.Errorf("plugin manifest: tools[%d].actions[%d] must not be empty", i, j)
			}
			if !actionPattern.MatchString(action) {
				return fmt.Errorf("plugin manifest: tools[%d].actions[%d] %q must match pattern ^[a-z][a-z0-9_]*$", i, j, action)
			}
			if seenActions[action] {
				return fmt.Errorf("plugin manifest: tools[%d] %q has duplicate action %q", i, tool.Name, action)
			}
			seenActions[action] = true
		}
		if tool.Schema != "" && !strings.HasSuffix(tool.Schema, ".json") {
			return fmt.Errorf("plugin manifest: tools[%d].schema %q must end in .json", i, tool.Schema)
		}
	}
	return nil
}

var placementNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidPlacementName reports whether name is an exact, non-builtin placement.
func ValidPlacementName(name string) bool {
	return name != "pool" && name != "adhoc" && placementNamePattern.MatchString(name)
}

// A placement capability must be a worker-category declaration at the "cloud"
// trust level, served over stdio.
const (
	placementCategory  = "worker"
	placementTrust     = "cloud"
	placementTransport = "stdio"
)

// ValidatePlacementCapabilities validates declarations independently of activation.
func ValidatePlacementCapabilities(components ComponentMap, transport string) error {
	seen := make(map[string]bool)
	for _, component := range components.Names() {
		c := components.Get(component)
		if c == nil {
			continue
		}
		for _, capability := range c.Capabilities {
			name, isPlacement := strings.CutPrefix(strings.ToLower(strings.TrimSpace(capability.Name)), "placement:")
			if !isPlacement {
				continue
			}
			if !ValidPlacementName(name) || capability.Name != "placement:"+name || capability.Category != placementCategory || capability.Trust != placementTrust || transport != placementTransport {
				return fmt.Errorf("component %q: invalid placement capability, expected placement:<name> with category %q, trust %q and transport %q", component, placementCategory, placementTrust, placementTransport)
			}
			if seen[name] {
				return fmt.Errorf("duplicate placement capability %q", name)
			}
			seen[name] = true
		}
	}
	return nil
}
