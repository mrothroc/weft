package releases

import (
	"fmt"
	"regexp"
	"strings"
)

// namespaceRe matches a valid label namespace: lowercase alphanumeric and
// hyphens. Mirrors internal/mcp/labels.go (which is not importable from
// pkg/) so the shared handler can validate labels equivalently in both
// modes.
var namespaceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidateLabel checks that a label string has the form "namespace:value"
// where namespace is lowercase alphanumeric + hyphens and value is
// non-empty. Mirrors internal/mcp.ValidateLabel — kept in-sync because
// pkg/ cannot import internal/.
func ValidateLabel(label string) error {
	if label == "" {
		return fmt.Errorf("label must not be empty")
	}
	idx := strings.IndexByte(label, ':')
	if idx < 0 {
		return fmt.Errorf("label %q must contain exactly one colon separating namespace and value", label)
	}
	namespace := label[:idx]
	value := label[idx+1:]
	if namespace == "" {
		return fmt.Errorf("label %q has empty namespace", label)
	}
	if !namespaceRe.MatchString(namespace) {
		return fmt.Errorf("label namespace %q must be lowercase alphanumeric and hyphens", namespace)
	}
	if value == "" {
		return fmt.Errorf("label %q has empty value", label)
	}
	return nil
}

// ParseLabels splits a comma-separated label string and validates each
// label. Mirrors internal/mcp.ParseLabels exactly so the shared and
// local code paths produce identical results from identical raw input.
func ParseLabels(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	labels := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if err := ValidateLabel(p); err != nil {
			return nil, err
		}
		labels = append(labels, p)
	}
	return labels, nil
}

// SplitStatusFilter trims and drops empty entries from a comma-separated
// status filter string. Returns nil for an empty input. Shared between
// the local and cloud release adapters AND the shared handler's List
// op so all three call sites use the same tokenisation rules — closes
// an earlier duplication finding.
//
// Status validation is NOT performed here — the shared handler's List
// (and the adapters that feed it) validate each token against the
// canonical status set. SplitStatusFilter is the pure split-and-trim
// step that precedes that validation.
func SplitStatusFilter(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := parts[:0]
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
