package plugin

import (
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/mod/semver"
)

var semverRe = regexp.MustCompile(`^(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(-[a-zA-Z0-9.-]+)?(\+[a-zA-Z0-9.-]+)?$`)

var depVersionRe = regexp.MustCompile(`^(>=|>|=|<|<=)?\s*((?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(-[a-zA-Z0-9.-]+)?(\+[a-zA-Z0-9.-]+)?)$`)

var depOperatorPrefixRe = regexp.MustCompile(`^(?:>=|<=|>|<|=)\s*`)

// ValidateSemver returns an error if v is not a valid semantic version.
func ValidateSemver(v string) error {
	if !semverRe.MatchString(v) {
		return fmt.Errorf("invalid semver %q: must match X.Y.Z[-prerelease][+build]", v)
	}
	return nil
}

// CompareSemver compares two semantic versions in the repo's canonical
// X.Y.Z[-prerelease][+build] form (no leading "v"). It returns -1 if a is
// older than b, 0 if they are equal in precedence, and +1 if a is newer,
// using SemVer 2.0.0 precedence rules (build metadata is ignored). Both
// inputs must be valid per ValidateSemver; an invalid input returns an error.
func CompareSemver(a, b string) (int, error) {
	if err := ValidateSemver(a); err != nil {
		return 0, err
	}
	if err := ValidateSemver(b); err != nil {
		return 0, err
	}
	return semver.Compare("v"+a, "v"+b), nil
}

// ValidateDepVersion validates a dependency version constraint string.
// Supported formats: "1.0.0" (exact), ">=1.0.0", ">1.0.0", "=1.0.0", "<2.0.0", "<=1.5.0".
// Range expressions (e.g., ">=1.0.0 <2.0.0") are not supported.
func ValidateDepVersion(v string) error {
	v = strings.TrimSpace(v)
	// A single constraint may contain whitespace only between the operator and
	// the version (e.g. ">= 1.0.0"), which depVersionRe permits. Whitespace that
	// remains after stripping the operator separates two version tokens and marks
	// an unsupported range expression (e.g. ">=1.0.0 <2.0.0").
	if strings.ContainsAny(depOperatorPrefixRe.ReplaceAllString(v, ""), " \t") {
		return fmt.Errorf("range expressions are not supported: %q", v)
	}
	if !depVersionRe.MatchString(v) {
		return fmt.Errorf("invalid dependency version constraint %q", v)
	}
	return nil
}

// ParseDepVersion extracts the operator and version from a dependency version constraint.
// If no operator is provided, "=" is assumed.
func ParseDepVersion(v string) (operator string, version string, err error) {
	v = strings.TrimSpace(v)
	if err := ValidateDepVersion(v); err != nil {
		return "", "", err
	}
	m := depVersionRe.FindStringSubmatch(v)
	op := m[1]
	ver := m[2]
	if op == "" {
		op = "="
	}
	return op, ver, nil
}

// ValidateManifestFull performs extended validation beyond the basic checks in ParseManifest.
// This includes semver validation and dependency version constraint validation.
func ValidateManifestFull(m *Manifest) error {
	if err := ValidateSemver(m.Version); err != nil {
		return fmt.Errorf("plugin manifest: %w", err)
	}
	for i, dep := range m.Dependencies {
		if dep.Name == "" {
			return fmt.Errorf("plugin manifest: dependency[%d]: name is required", i)
		}
		if dep.Version == "" {
			return fmt.Errorf("plugin manifest: dependency %q: version is required", dep.Name)
		}
		if err := ValidateDepVersion(dep.Version); err != nil {
			return fmt.Errorf("plugin manifest: dependency %q: %w", dep.Name, err)
		}
	}
	return nil
}
