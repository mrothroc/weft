package executor

import "net"

// EgressAllowed reports whether the given host is permitted by this policy.
// Returns false if network access is disabled regardless of the allowlist.
// Linear scan is acceptable here — egress allowlists are typically < 10 entries.
func (p *SecurityPolicy) EgressAllowed(host string) bool {
	if !p.AllowNetwork {
		return false
	}

	if normalizedHost, _, err := net.SplitHostPort(host); err == nil {
		host = normalizedHost
	}

	for _, allowed := range p.EgressAllowlist {
		if allowed == host {
			return true
		}
	}
	return false
}
