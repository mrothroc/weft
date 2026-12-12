// Command cli-test-build-context preserves the actual invoking Go build configuration.
//
// When WEFT_PACKAGE_TIMING_OUT is set (make check's `test` target), it also runs
// the Go command unchanged, streams its human-readable output, and records the
// package-level Elapsed values read off the ordinary `ok`/`FAIL` summary lines
// for check-package-budgets.
package main

import (
	"os"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func main() {
	if out := os.Getenv(timingEnv); out != "" {
		// Unset so the child Go command (and any nested shim) cannot capture twice.
		_ = os.Unsetenv(timingEnv)
		os.Exit(runCaptured(out, os.Args[1:]))
	}
	os.Exit(cliartifact.RunGoCommand(os.Args[1:]))
}
