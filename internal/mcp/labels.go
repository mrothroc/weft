package mcp

import (
	"fmt"
	"regexp"
	"strings"
)

// namespaceRe matches a valid label namespace: lowercase alphanumeric and hyphens.
var namespaceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidateLabel checks that a label string has the form "namespace:value" where
// namespace is lowercase alphanumeric + hyphens and value is non-empty.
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

// ParseLabels splits a comma-separated label string and validates each label.
// It returns the validated labels or the first validation error encountered.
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
