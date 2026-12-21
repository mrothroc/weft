package verification

import (
	"slices"
	"strings"
	"time"
)

// goTestCommand builds the test command from its prefix with -v always present.
//
// An earlier fix addressed that `go test` used to be invoked without -v,
// but indexTestBoundaries keys off `=== RUN <testName>` lines that only
// appear in verbose mode, so the classifier's panic/error-line attribution
// silently never matched in default mode. Routing every invocation through
// this helper makes -v a structural invariant and is unit-tested in
// TestGoTestArgs_IncludesVerboseFlag.
//
// The per-binary go test timeout is derived from the gate's effective test
// budget so go test's own default cannot kill a package before the gate's
// deadline. A caller-supplied -timeout stays authoritative up to that limit.
func goTestCommand(prefix, pkgs []string, budget time.Duration) (string, []string) {
	if len(prefix) == 0 {
		prefix = []string{"go", "test"}
	}
	args := make([]string, 0, len(prefix)+len(pkgs)+4)
	args = append(args, prefix[1:]...)
	args = applyGoTestTimeout(args, goTestPerBinaryTimeout(budget))
	// An explicit count disables Go's test result cache and its access logs.
	// Preserve repeat counts supplied by the project, including through wrappers.
	if !slices.ContainsFunc(args, isCountFlag) {
		args = append(args, "-count=1")
	}
	args = append(args, "-v")
	args = append(args, pkgs...)
	return prefix[0], args
}

func isCountFlag(arg string) bool {
	key, _, _ := strings.Cut(arg, "=")
	switch key {
	case "-count", "--count", "-test.count", "--test.count":
		return true
	}
	return false
}

// applyGoTestTimeout leaves a caller-supplied -timeout in place, clamped to
// limit, or appends the derived limit when the prefix carries none.
func applyGoTestTimeout(args []string, limit time.Duration) []string {
	found := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-timeout" || arg == "--timeout":
			found = true
			if i+1 < len(args) {
				if duration, err := time.ParseDuration(args[i+1]); err == nil && (duration <= 0 || duration > limit) {
					args[i+1] = limit.String()
				}
				i++
			}
		case strings.HasPrefix(arg, "-timeout=") || strings.HasPrefix(arg, "--timeout="):
			found = true
			key, value, _ := strings.Cut(arg, "=")
			if duration, err := time.ParseDuration(value); err == nil && (duration <= 0 || duration > limit) {
				args[i] = key + "=" + limit.String()
			}
		}
	}
	if !found {
		args = append(args, "-timeout="+limit.String())
	}
	return args
}
