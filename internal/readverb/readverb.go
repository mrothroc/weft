// Package readverb owns the neutral action-name convention for storage reads.
package readverb

import "strings"

// IsRead classifies read actions. Unknown actions and get-or-create actions
// retain write resolution.
func IsRead(action string) bool {
	if action == "await" || action == "suggest" {
		return true
	}
	if strings.HasPrefix(action, "get_or_create") || strings.HasPrefix(action, "get-or-create") {
		return false
	}
	for _, verb := range []string{"list", "get", "search", "has"} {
		if action == verb || strings.HasPrefix(action, verb+"_") || strings.HasPrefix(action, verb+"-") {
			return true
		}
	}
	return false
}
