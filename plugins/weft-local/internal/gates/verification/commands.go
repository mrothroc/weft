package verification

// goTestCommand builds the test command from its prefix with `-v` always present.
//
// An earlier fix addressed that `go test` used to be invoked without -v,
// but indexTestBoundaries keys off `=== RUN <testName>` lines that only
// appear in verbose mode, so the classifier's panic/error-line attribution
// silently never matched in default mode. Routing every invocation through
// this helper makes -v a structural invariant and is unit-tested in
// TestGoTestArgs_IncludesVerboseFlag.
func goTestCommand(prefix, pkgs []string) (string, []string) {
	if len(prefix) == 0 {
		prefix = []string{"go", "test"}
	}
	args := make([]string, 0, len(prefix)+len(pkgs))
	args = append(args, prefix[1:]...)
	args = append(args, "-v")
	args = append(args, pkgs...)
	return prefix[0], args
}
