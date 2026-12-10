// Command verify-module-selfcontained proves that every Go module listed in
// the workspace's go.work `use` block declares its own requirements, by
// building and vetting each one with GOWORK=off.
//
// Both `go build ./...` and `go vet ./...` are required. `go build` ignores
// _test.go files, so a module whose go.mod omits a dependency imported only
// from a test file builds green and would pass a build-only guard. `go vet`
// type-checks test files (without linking or running test binaries) and fails
// on exactly that missing requirement. Vet's other diagnostics are legitimate
// module failures too, so the guard does not try to classify them; it only
// records which of build/vet produced the output.
//
// Why this is a distinct claim from `check-modules`: that target runs
// `go test ./...` in the nested modules with the workspace ACTIVE, so
// resolution flows through go.work. A package whose import is satisfied only
// by some *other* workspace module's require directive therefore compiles and
// tests green even though the module's own go.mod is incomplete. That is
// structurally invisible from inside the workspace, and it breaks every
// consumer that resolves the module on its own (a downstream consumer vendors core and
// sdlc-contract separately; a plain `go build` from a checkout not named by a
// go.work fails).
//
// The module list is read from go.work at RUNTIME, never hardcoded, so a
// fourth workspace module is covered automatically.
//
// Fail-closed contract: an unreadable or absent go.work, an empty `use` block,
// or a missing module directory is an operational error (exit 2). A degenerate
// "zero modules checked" result must never read as a pass.
//
// WHAT THIS DOES NOT PROVE: that a module is independently TESTABLE. `go build`
// and `go vet` never run a test binary, so a test that reads a file outside its
// own module's tree -- core/process used to read
// plugins/weft-local/workflows/default.yaml -- passes this guard and fails a
// standalone `go test ./...`; one that Skips when a sibling tree is absent
// passes both while checking nothing (a skipped test is not a passing test).
// `check-modules` is where tests run, and
// it runs them with the workspace ACTIVE, so it cannot see this gap either.
// This guard's reach is dependency resolution only; it is not a testability
// proof, and its name must not be read as one.
//
// Exit codes: 0 all modules build with GOWORK=off; 1 at least one module does
// not (the offending module directory is named and its build output printed);
// 2 operational error (no/empty/malformed go.work, missing module directory).
//
// See docs/adr/0009-active-project-workflow-dispatch.md for the house
// file-tier loading pattern and docs/adr/0007-diff-scoped-pre-commit-lint.md
// for why check-modules exists as the module loop.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const guardName = "verify-module-selfcontained"

// workFile is the subset of `go work edit -json` this guard consumes. The
// on-disk field is DiskPath; Path is accepted as a defensive fallback for a
// toolchain that renamed it. (ADR 0005 already records that `go work edit
// -json` omits some directives, so the reader tolerates absence rather than
// assuming a complete document.)
type workFile struct {
	Use []struct {
		DiskPath string `json:"DiskPath"`
		Path     string `json:"Path"`
	} `json:"Use"`
}

// module is one workspace member. label is the go.work-relative spelling
// ("core", ".", "modb") used in messages; dir is the absolute directory the
// build runs in.
type module struct {
	label string
	dir   string
}

type buildFailure struct {
	module module
	output string
}

// operationalError marks a failure that is NOT a statement about the module's
// go.mod (a missing directory, an unresolvable toolchain, a killed process).
// Such a failure must refuse rather than be attributed to the module.
type operationalError struct{ detail string }

func (e *operationalError) Error() string { return e.detail }

// findGoWork walks up from start looking for a go.work file.
func findGoWork(start string) (string, error) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", start, err)
	}
	for {
		candidate := filepath.Join(dir, "go.work")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.work found in %q or any parent directory", start)
		}
		dir = parent
	}
}

// readModules asks the go command to parse go.work. Running the parser rather
// than regexing the file means a `use` spelled across lines, with comments, or
// with a relative path is read exactly as the toolchain reads it.
func readModules(goWorkPath string) ([]module, error) {
	cmd := exec.Command("go", "work", "edit", "-json", goWorkPath)
	cmd.Env = envWithGOWORKOff()
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			return nil, fmt.Errorf("read %s: %w\n%s", goWorkPath, err, strings.TrimRight(string(exitErr.Stderr), "\n"))
		}
		return nil, fmt.Errorf("read %s: %w", goWorkPath, err)
	}
	var wf workFile
	if err := json.Unmarshal(out, &wf); err != nil {
		return nil, fmt.Errorf("parse `go work edit -json` output for %s: %w", goWorkPath, err)
	}
	if len(wf.Use) == 0 {
		return nil, fmt.Errorf("%s has an empty use block; refusing to report success for zero modules", goWorkPath)
	}
	workDir := filepath.Dir(goWorkPath)
	modules := make([]module, 0, len(wf.Use))
	for i, use := range wf.Use {
		diskPath := use.DiskPath
		if diskPath == "" {
			diskPath = use.Path
		}
		if diskPath == "" {
			return nil, fmt.Errorf("%s use entry %d carries no disk path", goWorkPath, i)
		}
		dir := diskPath
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(workDir, diskPath)
		}
		modules = append(modules, module{label: filepath.ToSlash(diskPath), dir: filepath.Clean(dir)})
	}
	return modules, nil
}

// checkModule runs `go build ./...` and then `go vet ./...` in dir with
// GOWORK=off, returning the first failure's output (labelled with the command
// that produced it). It is a package variable so tests can substitute a fake
// checker; production always uses the real go command.
var checkModule = realCheckModule

func realCheckModule(m module) (string, error) {
	info, err := os.Stat(m.dir)
	if err != nil || !info.IsDir() {
		return "", &operationalError{detail: fmt.Sprintf("module directory %s does not exist", m.dir)}
	}
	// build first: it is the cheaper check and its failure is the common case.
	// vet follows to cover test-only imports that build cannot see.
	for _, step := range []string{"build", "vet"} {
		cmd := exec.Command("go", step, "-mod=readonly", "./...")
		cmd.Dir = m.dir
		cmd.Env = envWithGOWORKOff()
		var combined bytes.Buffer
		cmd.Stdout = &combined
		cmd.Stderr = &combined
		runErr := cmd.Run()
		if runErr == nil {
			continue
		}
		if _, ok := runErr.(*exec.ExitError); !ok {
			// The go command itself could not be started (e.g. not on PATH).
			// That is not a statement about go.mod, so refuse rather than
			// attribute it to the module.
			return "", &operationalError{detail: fmt.Sprintf("module %s: `go %s ./...` could not be run: %v", m.dir, step, runErr)}
		}
		out := combined.String()
		if strings.TrimSpace(out) == "" {
			// A silent failure must not render as an empty block.
			out = runErr.Error()
		}
		return fmt.Sprintf("`go %s ./...` failed:\n%s", step, out), runErr
	}
	return "", nil
}

// envWithGOWORKOff returns the current environment with GOWORK forced to off.
// Any inherited GOWORK is dropped first so the value is unambiguous.
func envWithGOWORKOff() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GOWORK=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOWORK=off")
}

// run evaluates every workspace module and returns the guard's exit code. It
// reports through the supplied writers so tests can observe the exact message
// without capturing os.Stderr.
func run(root string, stdout, stderr io.Writer) int {
	goWorkPath, err := findGoWork(root)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", guardName, err)
		return 2
	}
	modules, err := readModules(goWorkPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", guardName, err)
		return 2
	}

	var failures []buildFailure
	var operational []string
	for _, m := range modules {
		output, checkErr := checkModule(m)
		if checkErr == nil {
			continue
		}
		var opErr *operationalError
		if errors.As(checkErr, &opErr) {
			operational = append(operational, opErr.detail)
			continue
		}
		exitErr, ok := checkErr.(*exec.ExitError)
		if !ok {
			// Any non-ExitError execution failure (the go binary could not be
			// started at all) is operational, never a module verdict.
			operational = append(operational, fmt.Sprintf("module %s: %v", m.dir, checkErr))
			continue
		}
		if exitErr.ExitCode() < 0 {
			// Killed by a signal (e.g. the toolchain could not be resolved):
			// that is not a statement about go.mod, so refuse rather than
			// attribute it to the module.
			operational = append(operational, fmt.Sprintf("module %s: go command terminated abnormally: %v\n%s", m.dir, checkErr, output))
			continue
		}
		failures = append(failures, buildFailure{module: m, output: output})
	}

	if len(operational) > 0 {
		_, _ = fmt.Fprintf(stderr, "%s: could not evaluate %d of %d module(s):\n", guardName, len(operational), len(modules))
		for _, detail := range operational {
			for _, line := range strings.Split(strings.TrimRight(detail, "\n"), "\n") {
				_, _ = fmt.Fprintf(stderr, "  %s\n", line)
			}
		}
		return 2
	}

	if len(failures) > 0 {
		_, _ = fmt.Fprintf(stderr, "%s: %d of %d module(s) listed in %s fail `go build`/`go vet` with GOWORK=off:\n",
			guardName, len(failures), len(modules), goWorkPath)
		for _, f := range failures {
			_, _ = fmt.Fprintf(stderr, "\n  module %s (%s):\n", f.module.label, f.module.dir)
			for _, line := range strings.Split(strings.TrimRight(f.output, "\n"), "\n") {
				_, _ = fmt.Fprintf(stderr, "    %s\n", line)
			}
		}
		_, _ = fmt.Fprintf(stderr,
			"\n  Each module in go.work must declare every requirement in its OWN go.mod.\n"+
				"  A requirement satisfied only by another workspace module passes in the workspace\n"+
				"  and nowhere else. Fix with: ( cd <module> && GOWORK=off go mod tidy )\n")
		return 1
	}

	labels := make([]string, 0, len(modules))
	for _, m := range modules {
		labels = append(labels, m.label)
	}
	sort.Strings(labels)
	_, _ = fmt.Fprintf(stdout, "%s: OK (%d module(s) build and vet with GOWORK=off: %s; resolution only, tests not run)\n", guardName, len(modules), strings.Join(labels, ", "))
	return 0
}

func main() {
	root := flag.String("root", ".", "directory to start the go.work search from")
	flag.Parse()
	os.Exit(run(*root, os.Stdout, os.Stderr))
}
