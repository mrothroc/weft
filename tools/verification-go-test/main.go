// Command verification-go-test builds the binaries Weft's tests execute and preserves the Go test build context.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func main() { entry(repositoryLint) }

func entry(lint func([]string) error) {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "verification-go-test: resolve executable: %v\n", err)
		os.Exit(2)
	}
	os.Exit(run(executable, os.Args[1:], os.Stderr, lint, prepareBuildToolchain, buildTestBinaries, cliartifact.RunGoCommand))
}

func run(executable string, args []string, stderr io.Writer, lint func([]string) error, preflight func(io.Writer) error, stage func() error, runGo func([]string) int) int {
	// RunGoCommand copies its caller as the invocation-local go shim for nested builds.
	if name := filepath.Base(executable); name == "go" || name == "go.exe" {
		return runGo(args)
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 || args[0] != "test" {
		_, _ = fmt.Fprintln(stderr, "usage: verification-go-test -- test [flags/packages]")
		return 2
	}
	defer restoreBuildEnvironment()()
	if err := preflight(stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build toolchain preflight failed: %v\n", err)
		return 1
	}
	if err := stage(); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build test binaries with make: %v\n", err)
		return 1
	}
	if lint != nil {
		if err := lint(args[1:]); err != nil {
			_, _ = fmt.Fprintf(stderr, "verification-go-test: lint: %v\n", err)
			return 1
		}
	}
	return runGo(args)
}

// Make checks support only. Verify exact equality independently after selection.
func checkBuildToolchain(stderr io.Writer) error {
	// The verification gate invokes this command from the repository root.
	cmd := exec.Command("internal/scripts/check-build-toolchain")
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	return cmd.Run()
}

// Tests execute the host binary at the repository root and the staged bundled
// plugin; a fresh checkout has neither, and make owns both recipes.
func buildTestBinaries() error {
	// The verification gate invokes this command from the repository root.
	cmd := exec.Command("make", "-s", "build")
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
