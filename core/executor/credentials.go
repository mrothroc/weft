package executor

import (
	"fmt"
	"regexp"
)

// validEnvVarKey matches POSIX-compliant environment variable names.
var validEnvVarKey = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// CredentialEnvVars returns credentials formatted as "KEY=VALUE" strings
// suitable for passing to exec.Cmd.Env. Returns an error if any key
// contains illegal characters.
func (p *SecurityPolicy) CredentialEnvVars() ([]string, error) {
	if len(p.Credentials) == 0 {
		return nil, nil
	}
	vars := make([]string, 0, len(p.Credentials))
	for k, v := range p.Credentials {
		if !validEnvVarKey.MatchString(k) {
			return nil, fmt.Errorf("invalid credential env var key %q: must match [a-zA-Z_][a-zA-Z0-9_]*", k)
		}
		vars = append(vars, k+"="+v)
	}
	return vars, nil
}
