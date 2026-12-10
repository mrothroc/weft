package plugin

import (
	"strings"
	"testing"
)

// The pure version-string validators (ValidateSemver, ValidateDepVersion,
// ParseDepVersion) are single-sourced in core/plugin and tested there
// (core/plugin/validate_test.go). ValidateManifestFull stays in this package
// because it is coupled to this package's own Manifest type, so its tests
// remain here.

func TestValidateManifestFull_ValidManifest(t *testing.T) {
	m := &Manifest{
		Name:      "test-plugin",
		Version:   "1.0.0",
		Transport: "stdio",
		Binary:    "test",
		Dependencies: []Dependency{
			{Name: "dep-a", Version: ">=1.0.0"},
		},
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	if err := ValidateManifestFull(m); err != nil {
		t.Errorf("ValidateManifestFull: %v", err)
	}
}

func TestValidateManifestFull_BadVersion(t *testing.T) {
	m := &Manifest{
		Name:      "test-plugin",
		Version:   "1.0",
		Transport: "stdio",
		Binary:    "test",
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	if err := ValidateManifestFull(m); err == nil {
		t.Fatal("expected error for invalid semver")
	}
}

func TestValidateManifestFull_BadDepVersion(t *testing.T) {
	m := &Manifest{
		Name:      "test-plugin",
		Version:   "1.0.0",
		Transport: "stdio",
		Binary:    "test",
		Dependencies: []Dependency{
			{Name: "dep-a", Version: ">=1.0.0 <2.0.0"},
		},
		Components: NewComponentMap(map[string]*Component{
			"gates": &Component{Enabled: true},
		}),
	}
	err := ValidateManifestFull(m)
	if err == nil {
		t.Fatal("expected error for range dep version")
	}
	if !strings.Contains(err.Error(), "dep-a") {
		t.Errorf("error should mention dependency name, got: %v", err)
	}
}
