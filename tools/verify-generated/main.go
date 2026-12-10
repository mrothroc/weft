// Command verify-generated checks regenerated outputs without writing to its input tree.
package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
)

type fileState struct {
	Data []byte
	Mode uint32
	Link string
}
type options struct {
	runner   func(context.Context, string, []string) ([]byte, error)
	coverage func(context.Context, string) ([]string, error)
}

type sourceSnapshot struct {
	head    string
	stages  []byte
	objects string
	inputs  map[string]fileState
	working map[string]fileState
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(entry(ctx, os.Args[1:], os.Stdout))
}
func entry(ctx context.Context, args []string, out io.Writer) int {
	if !validArguments(args) {
		return operational(out, "arguments", fmt.Errorf("%s", strings.TrimSpace(usageText)))
	}
	if args[0] == "--selftest" {
		if err := selftest(out); err != nil {
			_, _ = fmt.Fprintf(out, "ERROR: verify-generated-selftest: %v\n", err)
			return 1
		}
		if len(args) == 2 {
			if err := targetSelftest(ctx, args[1], out); err != nil {
				_, _ = fmt.Fprintf(out, "ERROR: verify-generated target selftest: %v\n", err)
				return 1
			}
		}
		return 0
	}
	if args[0] == "--registered" {
		root, err := filepath.Abs(args[1])
		if err != nil {
			return operational(out, "root", err)
		}
		registryTool, err := filepath.Abs(args[2])
		if err != nil {
			return operational(out, "registry tool", err)
		}
		resolve := func(ctx context.Context, root string) ([]string, error) {
			return registeredCoverage(ctx, root, registryTool)
		}
		specs, err := resolve(ctx, root)
		if err != nil {
			return operational(out, "coverage", err)
		}
		return verify(ctx, root, specs, out, options{coverage: resolve})
	}
	return verify(ctx, args[0], args[1:], out, options{})
}
func operational(out io.Writer, stage string, err error) int {
	_, _ = fmt.Fprintf(out, "ERROR: verify-generated could not evaluate %s: %v\n", stage, err)
	return 2
}
func verify(ctx context.Context, root string, specs []string, out io.Writer, opts options) int {
	root, err := filepath.Abs(root)
	if err != nil {
		return operational(out, "root", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return operational(out, "root", err)
	}
	if len(specs) == 0 {
		return operational(out, "arguments", fmt.Errorf("no generated output pathspecs"))
	}
	saved, err := captureSource(ctx, root, specs)
	if err != nil {
		return operational(out, "source snapshot", err)
	}
	owner, err := os.MkdirTemp("", "weft_verify_generated_")
	if err != nil {
		return operational(out, "temporary tree", err)
	}
	defer func() {
		if err := os.RemoveAll(owner); err != nil {
			_, _ = fmt.Fprintf(out, "WARNING: temporary cleanup failed: %v\n", err)
		}
	}()
	owner, err = filepath.EvalSymlinks(owner)
	if err != nil {
		return operational(out, "temporary tree", err)
	}
	copyRoot := filepath.Join(owner, "tree")
	if err := copyInputs(copyRoot, saved.inputs); err != nil {
		return operational(out, "input copy", err)
	}
	if err := prepareGit(ctx, copyRoot, saved); err != nil {
		return operational(out, "private index", err)
	}
	if opts.coverage != nil {
		selected, err := opts.coverage(ctx, copyRoot)
		if err != nil {
			return operational(out, "snapshot coverage", err)
		}
		if !reflect.DeepEqual(selected, specs) {
			return operational(out, "snapshot coverage", fmt.Errorf("coverage changed during snapshot; retry on a stable tree"))
		}
	}
	committed, err := headStates(ctx, copyRoot, specs)
	if err != nil {
		return operational(out, "HEAD enumeration", err)
	}
	env, err := generationEnvironment(copyRoot, filepath.Join(owner, "bin"))
	if err != nil {
		return operational(out, "generation environment", err)
	}
	runner := opts.runner
	if runner == nil {
		runner = generate
	}
	log, err := runner(ctx, copyRoot, env)
	if err != nil {
		_, _ = fmt.Fprint(out, string(log))
		return operational(out, "generation", err)
	}
	fresh, err := selectedStates(ctx, copyRoot, specs)
	if err != nil {
		return operational(out, "generated outputs", err)
	}
	current, err := captureSource(ctx, root, specs)
	if err != nil {
		return operational(out, "source consistency", err)
	}
	if saved.head != current.head || !bytes.Equal(saved.stages, current.stages) || !reflect.DeepEqual(saved.inputs, current.inputs) || !reflect.DeepEqual(saved.working, current.working) {
		return operational(out, "source consistency", fmt.Errorf("source changed during verification; retry on a stable tree"))
	}
	workingDiff := differences(saved.working, fresh)
	committedDiff := differences(committed, fresh)
	finding := false
	if len(workingDiff) != 0 {
		finding = true
		_, _ = fmt.Fprintln(out, "ERROR: verify-generated: WORKTREE_GENERATED_MISMATCH: working-tree generated files differ from fresh generation; no working-tree files were changed.")
		printPaths(out, workingDiff)
		_, _ = fmt.Fprintln(out, "Preserve and review the edit; change its canonical source if intended, then explicitly run make generate and review the result.")
	}
	if len(committedDiff) != 0 {
		finding = true
		_, _ = fmt.Fprintln(out, "ERROR: verify-generated: COMMITTED_GENERATED_DRIFT: committed generated files differ from fresh generation.")
		printPaths(out, committedDiff)
		_, _ = fmt.Fprintln(out, "Explicitly run make generate, then review and commit the generated result.")
	}
	if finding {
		return 1
	}
	_, _ = fmt.Fprintf(out, "verify-generated: OK (%d selected pathspecs match fresh generation and HEAD; unregistered outputs are not checked)\n", len(specs))
	return 0
}
func printPaths(out io.Writer, paths []string) {
	for _, path := range paths {
		_, _ = fmt.Fprintf(out, "  %q\n", path)
	}
}
func differences(a, b map[string]fileState) []string {
	var result []string
	union := map[string]bool{}
	for p := range a {
		union[p] = true
	}
	for p := range b {
		union[p] = true
	}
	for p := range union {
		x, xOK := a[p]
		y, yOK := b[p]
		if xOK != yOK || !bytes.Equal(x.Data, y.Data) || x.Mode&0111 != y.Mode&0111 || x.Link != y.Link {
			result = append(result, p)
		}
	}
	sort.Strings(result)
	return result
}
func generate(ctx context.Context, root string, env []string) ([]byte, error) {
	makeCommand := os.Getenv("MAKE_FOR_SHELL")
	if makeCommand == "" {
		makeCommand = "make"
	}
	cmd := exec.CommandContext(ctx, makeCommand, "-j1", "generate") //nolint:gosec // MAKE_FOR_SHELL is an executable argv element, never shell text.
	cmd.Dir = root
	cmd.Env = env
	return cmd.CombinedOutput()
}
func baseEnvironment() []string {
	var env []string
	for _, v := range os.Environ() {
		key, _, _ := strings.Cut(v, "=")
		if strings.HasPrefix(key, "GIT_") {
			continue
		}
		switch key {
		case "MAKEFLAGS", "MFLAGS", "MAKEOVERRIDES", "MAKELEVEL", "MAKEFILES", "GOWORK", "PWD":
			continue
		}
		env = append(env, v)
	}
	return append(env, "GIT_OPTIONAL_LOCKS=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}
func git(ctx context.Context, root string, env []string, input []byte, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", root}, args...)...) //nolint:gosec // Fixed Git subcommands and literal argv; paths are never evaluated by a shell.
	cmd.Env = env
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	b, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, b)
	}
	return b, nil
}
