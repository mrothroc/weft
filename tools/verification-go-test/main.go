// Command verification-go-test builds the binaries Weft's tests execute and preserves the Go test build context.
package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func main() { entry(repositoryLint) }

func entry(lint func([]string) error) {
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "verification-go-test: resolve executable: %v\n", err)
		os.Exit(2)
	}
	invoke := cliartifact.RunGoCommand
	if name := filepath.Base(executable); name != "go" && name != "go.exe" && len(os.Args) > 2 && os.Args[1] == "--" && os.Args[2] == "pinned" {
		invoke = directTest
	}
	os.Exit(run(executable, os.Args[1:], os.Stderr, lint, prepareBuildToolchain, buildTestBinaries, invoke))
}

func run(executable string, args []string, stderr io.Writer, lint func([]string) error, preflight func(io.Writer) error, stage func() error, runGo func([]string) int) int {
	// RunGoCommand copies its caller as the invocation-local go shim for nested builds.
	if name := filepath.Base(executable); name == "go" || name == "go.exe" {
		return runGo(args)
	}
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	pinned := len(args) > 0 && args[0] == "pinned"
	if pinned {
		args = args[1:]
		if !slices.Equal(args, []string{"make", "-s", "build"}) && !consumerTest(args) {
			return 2
		}
	} else if len(args) == 0 || args[0] != "test" {
		_, _ = fmt.Fprintln(stderr, "usage: verification-go-test -- test [flags/packages]")
		return 2
	}
	defer restoreBuildEnvironment()()
	if err := preflight(stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build toolchain preflight failed: %v\n", err)
		return 1
	}
	if pinned && args[0] == "go" {
		return runGo(args[1:])
	}
	if err := stage(); err != nil {
		_, _ = fmt.Fprintf(stderr, "verification-go-test: build test binaries with make: %v\n", err)
		return 1
	}
	if pinned {
		return 0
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

// Consumer builds and tests are separate observed commands. Do not install
// the ordinary artifact shim in the environment of a consumer test.
func directTest(args []string) int {
	cmd := exec.Command("go", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState != nil {
			return cmd.ProcessState.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func consumerTest(args []string) bool {
	if len(args) != 8 && len(args) != 9 {
		return false
	}
	if !slices.Equal(args[:6], []string{"go", "test", "-json", "-count=1", "-p=1", "-parallel=1"}) {
		return false
	}
	value, ok := strings.CutPrefix(args[6], "-timeout=")
	limit, err := time.ParseDuration(value)
	if !ok || err != nil || limit <= 0 {
		return false
	}
	if len(args) == 9 && (!strings.HasPrefix(args[7], "-run=") || args[7] == "-run=") {
		return false
	}
	pkg, ok := strings.CutPrefix(args[len(args)-1], "./")
	return ok && filepath.IsLocal(pkg) && pkg != "." && filepath.Clean(pkg) == pkg && !strings.Contains(pkg, "...")
}
