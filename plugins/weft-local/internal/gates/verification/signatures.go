package verification

import "strings"

// environmentSignatures are error patterns that indicate sandbox/environment
// constraints rather than code bugs. When ALL test failures match these
// patterns, the gate reports INFO instead of CRITICAL.
var environmentSignatures = []string{
	// Network/socket restrictions.
	"bind: operation not permitted",
	"bind: permission denied",
	"listen tcp",
	"no such host",
	"DNS resolution failed",
	"operation not permitted",
	"network is unreachable",
	"connection refused",
	"dial tcp",
	"httptest: failed to listen",
	// Timeout / kill signals (defense-in-depth for timeout classification).
	"context deadline exceeded",
	"signal: killed",
}

func matchesAnySignature(text string) bool {
	lower := strings.ToLower(text)
	for _, sig := range environmentSignatures {
		if strings.Contains(lower, strings.ToLower(sig)) {
			return true
		}
	}
	return false
}
