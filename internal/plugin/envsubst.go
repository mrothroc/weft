package plugin

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

var envVarRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// SubstituteEnv replaces ${VAR} references in s with environment variable values.
// Returns an error if any referenced variable is not set.
func SubstituteEnv(s string) (string, error) {
	var errs []string
	result := envVarRe.ReplaceAllStringFunc(s, func(match string) string {
		varName := envVarRe.FindStringSubmatch(match)[1]
		val, ok := os.LookupEnv(varName)
		if !ok {
			errs = append(errs, varName)
			return match
		}
		return val
	})
	if len(errs) > 0 {
		return "", fmt.Errorf("unset environment variable(s): %s", strings.Join(errs, ", "))
	}
	return result, nil
}
