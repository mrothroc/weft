package gate

import "context"

// ViolationCategory is a canonical category for classifying gate violations.
type ViolationCategory string

const (
	CategoryNaming        ViolationCategory = "naming"
	CategoryArchitecture  ViolationCategory = "architecture"
	CategorySecurity      ViolationCategory = "security"
	CategoryTesting       ViolationCategory = "testing"
	CategoryErrorHandling ViolationCategory = "error-handling"
	CategoryPerformance   ViolationCategory = "performance"
	CategoryStyle         ViolationCategory = "style"
	CategoryDocumentation ViolationCategory = "documentation"
	CategoryCorrectness   ViolationCategory = "correctness"
	CategoryOther         ViolationCategory = "other"
	CategoryUnclassified  ViolationCategory = "unclassified"
)

// canonicalCategories is the set of valid categories for lookup.
var canonicalCategories = map[ViolationCategory]bool{
	CategoryNaming:        true,
	CategoryArchitecture:  true,
	CategorySecurity:      true,
	CategoryTesting:       true,
	CategoryErrorHandling: true,
	CategoryPerformance:   true,
	CategoryStyle:         true,
	CategoryDocumentation: true,
	CategoryCorrectness:   true,
	CategoryOther:         true,
	CategoryUnclassified:  true,
}

// ValidCategory returns true if the given category is a canonical category.
func ValidCategory(cat ViolationCategory) bool {
	return canonicalCategories[cat]
}

// ViolationClassifier classifies raw violation descriptions into canonical
// categories. Implementations must be safe for concurrent use.
//
// On classification failure, implementations should return
// (CategoryUnclassified, nil) rather than propagating errors — classification
// is enrichment, not a pipeline gate.
type ViolationClassifier interface {
	Classify(ctx context.Context, violation Violation) (ViolationCategory, error)
}
