// Package placement normalizes the host dispatch placement vocabulary.
package placement

import "fmt"

// Default is the placement selected when none is supplied.
const Default = "pool"

// Adhoc runs once in-process with host-owned lease authority.
const Adhoc = "adhoc"

// maxNameBytes bounds a provider placement name, matching the manifest rule.
const maxNameBytes = 63

// Normalize gives omitted placements the queue default. It accepts the
// built-in placements and any provider placement name, which dispatch then
// resolves against the registered providers; it refuses every other value.
func Normalize(value string) (string, error) {
	if value == "" {
		return Default, nil
	}
	if value == Default || value == Adhoc || validName(value) {
		return value, nil
	}
	return "", fmt.Errorf("placement must be pool, adhoc or a placement name ([a-z][a-z0-9-]{0,62}): %q", value)
}

// Named reports whether a normalized placement names a provider placement
// rather than a built-in one.
func Named(normalized string) bool {
	return normalized != Default && normalized != Adhoc
}

// validName is the manifest placement-name grammar [a-z][a-z0-9-]{0,62}.
func validName(value string) bool {
	if len(value) == 0 || len(value) > maxNameBytes || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for i := 1; i < len(value); i++ {
		c := value[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}
