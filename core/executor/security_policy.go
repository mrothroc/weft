package executor

import (
	"errors"
	"time"
)

// SecurityPolicy configures what is allowed for a workspace execution.
type SecurityPolicy struct {
	EgressAllowlist  []string          // allowed outbound hosts (for future enforcement)
	Credentials      map[string]string // env var name -> value (injected at runtime, not persisted)
	MaxExecutionTime time.Duration     // maximum time the execution may run
	AllowNetwork     bool              // false = no network access
}

// DefaultSecurityPolicy returns a SecurityPolicy with conservative defaults.
func DefaultSecurityPolicy() SecurityPolicy {
	return SecurityPolicy{
		EgressAllowlist:  nil,
		Credentials:      nil,
		MaxExecutionTime: 15 * time.Minute,
		AllowNetwork:     false,
	}
}

// Validate checks that the policy is internally consistent.
//
// Design note: requiring a non-empty EgressAllowlist when AllowNetwork is
// true is intentional. "Allow network with no restrictions" is a dangerous
// default that could permit unrestricted egress (data exfiltration,
// command-and-control callbacks). Callers must explicitly enumerate allowed
// hosts to opt in.
func (p *SecurityPolicy) Validate() error {
	if p.MaxExecutionTime <= 0 {
		return errors.New("MaxExecutionTime must be positive")
	}
	if p.AllowNetwork && len(p.EgressAllowlist) == 0 {
		return errors.New("AllowNetwork requires a non-empty EgressAllowlist")
	}
	return nil
}
