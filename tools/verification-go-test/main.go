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

func main() {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "verification-go-test: resolve executable: %v\n", err)
		os.Exit(2)
	}
	os.Exit(run(executable, os.Args[1:], os.Stderr, checkBuildToolchain, buildTestBinaries, cliartifact.RunGoCommand))
}

func run(executable string, args []string, stderr io.Writer, preflight func(io.Writer) error, stage func() error, runGo func([]string) int) int {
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
	if err := preflight(stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build toolchain preflight failed: %v\n", err)
		return 1
	}
	if err := stage(); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build test binaries with make: %v\n", err)
		return 1
	}
	return runGo(args)
}

// checkBuildToolchain refuses before make build when the ambient Go is not the
// exact go.work/go.mod pin. make build only runs check-supported-build-toolchain
// (the support window), so an ambient Go newer than the pin wins the automatic
// toolchain switch and the run later fails with binary_toolchain_mismatch. The
// default check-build-toolchain mode enforces exact-pin equality; the shared
// resolver owns the version, so this command restates none.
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
