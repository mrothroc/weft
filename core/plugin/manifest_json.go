package plugin

import (
	"encoding/json"
	"fmt"
)

// PackageManifest mirrors the canonical internal/plugin.PackageManifest;
// duplicated here because core/ is a standalone module that cannot import
// internal/. Keep validation rules in sync.
type PackageManifest struct {
	Name       string                          `json:"name"`
	Version    string                          `json:"version"`
	Transport  string                          `json:"transport,omitempty"`
	EntryPoint string                          `json:"entry_point"`
	Platforms  map[string]PackagePlatformEntry `json:"platforms,omitempty"`
	Components ComponentMap                    `json:"components"`
	Bundle     json.RawMessage                 `json:"bundle,omitempty"`
}

// PackagePlatformEntry specifies a platform-specific binary path.
type PackagePlatformEntry struct {
	BinaryPath string `json:"binary_path"`
}

// ParsePackageManifest parses and validates a registry plugin.json manifest.
func ParsePackageManifest(data []byte) (*PackageManifest, error) {
	var pm PackageManifest
	if err := json.Unmarshal(data, &pm); err != nil {
		return nil, fmt.Errorf("plugin.json: parsing manifest: %w", err)
	}
	if pm.Name == "" {
		return nil, fmt.Errorf("plugin.json: name is required")
	}
	if !namePattern.MatchString(pm.Name) {
		return nil, fmt.Errorf("plugin.json: name %q must match pattern ^[a-z0-9-]+$", pm.Name)
	}
	if pm.Version == "" {
		return nil, fmt.Errorf("plugin.json: version is required")
	}
	if pm.EntryPoint == "" {
		return nil, fmt.Errorf("plugin.json: entry_point is required")
	}
	if pm.Transport == "" {
		pm.Transport = "stdio"
	}
	if pm.Transport != "stdio" && pm.Transport != "http" {
		return nil, fmt.Errorf("plugin.json: transport must be \"stdio\" or \"http\", got %q", pm.Transport)
	}
	if !pm.Components.HasAny() && len(pm.Bundle) == 0 {
		return nil, fmt.Errorf("plugin.json: at least one component or bundle must be declared")
	}
	for platform, entry := range pm.Platforms {
		if entry.BinaryPath == "" {
			return nil, fmt.Errorf("plugin.json: platforms[%q].binary_path is required", platform)
		}
	}
	if err := ValidateDelegatedGateMethods(pm.Components, pm.Transport); err != nil {
		return nil, err
	}
	if err := ValidatePlacementCapabilities(pm.Components, pm.Transport); err != nil {
		return nil, err
	}
	return &pm, nil
}
