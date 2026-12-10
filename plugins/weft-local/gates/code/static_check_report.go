package code

import review "wefthq.dev/weft/plugins/weft-local/internal/review"

type staticCheckID int

const (
	fileIntegrity staticCheckID = iota
	secretPatterns
	markerPatterns
	goSyntaxAndLength
	companionTestPresence
)

var staticCheckNames = [...]string{
	fileIntegrity:         "file-integrity",
	secretPatterns:        "secret-patterns",
	markerPatterns:        "marker-patterns",
	goSyntaxAndLength:     "go-syntax-and-function-length",
	companionTestPresence: "go-companion-test-presence",
}

type staticCheckReport [len(staticCheckNames)]review.StructuralCheck

func (r *staticCheckReport) record(id staticCheckID, reason string) {
	// A later completed file cannot clear an earlier incomplete check.
	if r[id].Error == "" {
		r[id] = review.StructuralCheck{Name: staticCheckNames[id], Completed: reason == "", Error: reason}
	}
}

func (r *staticCheckReport) results() []review.StructuralCheck {
	results := make([]review.StructuralCheck, 0, len(r))
	for _, check := range r {
		if check.Name != "" {
			results = append(results, check)
		}
	}
	return results
}
