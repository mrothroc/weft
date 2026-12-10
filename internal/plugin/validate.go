package plugin

import (
	"fmt"

	coreplugin "wefthq.dev/weft/core/plugin"
)

// ValidateManifestFull performs extended validation beyond the basic checks in ParseManifest.
// This includes semver validation and dependency version constraint validation.
//
// The version-string validators (ValidateSemver, ValidateDepVersion) are single-sourced in
// core/plugin; this function remains here because it is coupled to this package's own Manifest
// type. It delegates the actual version checks to core/plugin so there is no duplicated
// validation logic.
func ValidateManifestFull(m *Manifest) error {
	if err := coreplugin.ValidateSemver(m.Version); err != nil {
		return fmt.Errorf("plugin manifest: %w", err)
	}
	for i, dep := range m.Dependencies {
		if dep.Name == "" {
			return fmt.Errorf("plugin manifest: dependency[%d]: name is required", i)
		}
		if dep.Version == "" {
			return fmt.Errorf("plugin manifest: dependency %q: version is required", dep.Name)
		}
		if err := coreplugin.ValidateDepVersion(dep.Version); err != nil {
			return fmt.Errorf("plugin manifest: dependency %q: %w", dep.Name, err)
		}
	}
	return nil
}
