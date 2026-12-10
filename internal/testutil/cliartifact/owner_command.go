package cliartifact

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/testutil/e2ehost"
)

// A Run-owned scope captures inputs before parallel tests can replace their
// environments. Selection stays lazy for listing and idle re-exec paths.
type goCommandScope struct {
	inputs        goOwnerInputs
	environment   []string
	root          string
	once          sync.Once
	real, program goExecutable
	expected      *BuildContext
	err           error
}

var commandScope *goCommandScope

func newGoCommandScope(environment []string, root string) (*goCommandScope, error) {
	inputs, err := captureGoOwnerInputs(environment)
	if err != nil {
		return nil, err
	}
	scope := &goCommandScope{inputs: inputs, environment: append([]string(nil), environment...), root: root}
	if environmentValue(environment, contextEnv) != "" && compiledBuildContext != "" {
		c, err := readBuildHandoff()
		if err != nil {
			return nil, err
		}
		scope.expected = &c
	}
	return scope, nil
}
func environmentValue(environment []string, name string) string {
	return environmentValueForOS(environment, name, runtime.GOOS)
}
func environmentValueForOS(environment []string, name, goos string) string {
	var value string
	for _, entry := range environment {
		key, candidate, ok := strings.Cut(entry, "=")
		if ok && environmentNameEqual(key, name, goos) {
			value = candidate
		}
	}
	return value
}
func (s *goCommandScope) resolve(ctx context.Context) {
	s.once.Do(func() {
		// Compiler identity belongs to the scope, not its first caller.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		selected, _, _, _, err := recoverGoOwnerFrom(s.inputs)
		if err != nil {
			s.err = err
			return
		}
		s.real, err = captureGoExecutableWithEnvironment(ctx, s.root, selected.path, s.environment)
		if err != nil {
			s.err = err
			return
		}
		if s.expected != nil && (s.real.path != s.expected.Go || s.real.digest != s.expected.GoSHA) {
			s.err = unsupported("compiler differs from captured build context")
			return
		}
		s.program = s.real
		if s.inputs.shim != "" {
			// The captured absolute shim's sibling binding, not later PATH or
			// GO_WEFT_CLI_REAL_GO, authenticates the selected real compiler.
			expectedOwner := ""
			if s.expected != nil {
				expectedOwner = s.expected.Inputs[s.inputs.shim]
			}
			ownerSHA, e := verifiedDigests.digest(s.inputs.shim, expectedOwner)
			if errors.Is(e, errDigestMismatch) {
				s.err = unsupported("shim differs from captured build context")
				return
			}
			if e != nil {
				s.err = e
				return
			}
			if s.expected != nil && (s.inputs.shim != s.expected.GoShim || ownerSHA != s.expected.Inputs[s.inputs.shim]) {
				s.err = unsupported("shim differs from captured build context")
				return
			}
			bound, e := readGoOwnerBinding(s.inputs.shim, ownerSHA)
			if e != nil {
				s.err = e
				return
			}
			if bound.path != s.real.path || bound.digest != s.real.digest {
				s.err = unsupported("shim compiler differs from captured identity")
				return
			}
			s.program = goExecutable{path: s.inputs.shim, digest: ownerSHA}
		}
	})
}
func selectedCommandScope(ctx context.Context) (*goCommandScope, error) {
	s := commandScope
	if s == nil {
		return nil, unsupported("missing command composition root")
	}
	s.resolve(ctx)
	if s.err != nil {
		return nil, s.err
	}
	if err := s.real.validate(); err != nil {
		return nil, err
	}
	if err := s.program.validate(); err != nil {
		return nil, err
	}
	return s, nil
}
func capturedRealGoPath(ctx context.Context) (string, error) {
	s, err := selectedCommandScope(ctx)
	if err != nil {
		return "", err
	}
	return s.real.path, nil
}

// OwnedGoFactory supplies telemetry's explicit command constructor.
func OwnedGoFactory(t *testing.T) func(...string) *exec.Cmd {
	t.Helper()
	return func(args ...string) *exec.Cmd { return OwnedGoCommand(t, nil, args...) }
}

// OwnedGoCommand preserves caller setup and requires the test tag on host builds.
// A nil context preserves the original non-context exec.Command behavior.
func OwnedGoCommand(t *testing.T, ctx context.Context, args ...string) *exec.Cmd {
	t.Helper()
	if len(args) >= 2 && isHostBuild(args[len(args)-1], args[:len(args)-1]) {
		selectionContext := ctx
		if selectionContext == nil {
			selectionContext = context.Background()
		}
		scope, err := selectedCommandScope(selectionContext)
		if err != nil {
			return &exec.Cmd{Args: append([]string{"go"}, args...), Err: err}
		}
		target := args[len(args)-1]
		flags, err := e2ehost.BuildFlags(selectionContext, scope.real.path, scope.root, scope.environment, args[:len(args)-1])
		if err != nil {
			return &exec.Cmd{Args: append([]string{"go"}, args...), Err: err}
		}
		args = append(flags, target)
	}
	return ownedGoCommand(ctx, args...)
}

func isHostBuild(target string, flags []string) bool {
	return len(flags) > 0 && flags[0] == "build" && e2ehost.IsHostTarget(target)
}

func hostBuildFlags(ctx context.Context, root, target string, flags, env []string) ([]string, error) {
	if !isHostBuild(target, flags) {
		return flags, nil
	}
	compiler, err := capturedRealGoPath(ctx)
	if err != nil {
		return nil, err
	}
	return e2ehost.BuildFlags(ctx, compiler, root, env, flags)
}
func ownedGoCommand(ctx context.Context, args ...string) *exec.Cmd {
	selectionContext := ctx
	if selectionContext == nil {
		selectionContext = context.Background()
	}
	s, err := selectedCommandScope(selectionContext)
	if err != nil {
		return &exec.Cmd{Args: append([]string{"go"}, args...), Err: err}
	}

	if ctx == nil {
		return exec.Command(s.program.path, args...)
	}
	cmd := exec.CommandContext(ctx, s.program.path, args...)
	return configureOwnedGoCommand(cmd)
}

// The shim's real Go child inherits this group. Configure only this launch
// boundary: putting the inner real Go in another group would let it escape.
// Core owns the group signal; WaitDelay is a pipe backstop, not drain evidence.
func configureOwnedGoCommand(cmd *exec.Cmd) *exec.Cmd {
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.StdioWaitDelay
	return cmd
}

func validateOwnedGoCommand(cmd *exec.Cmd) error {
	if cmd == nil {
		return unsupported("nil owned Go command")
	}
	if cmd.Err != nil {
		return cmd.Err
	}
	s, err := selectedCommandScope(context.Background())
	if err != nil {
		return err
	}
	if cmd.Path != s.program.path && cmd.Path != s.real.path {
		return unsupported("foreign Go command program")
	}
	return nil
}

// driverCommandEnvironment composes child hints from the verified owner identity.
func driverCommandEnvironment(ctx context.Context, c BuildContext, environment []string) ([]string, error) {
	s, err := selectedCommandScope(ctx)
	if err != nil {
		return nil, err
	}
	return driverEnvironmentForScope(c, environment, s)
}

func driverEnvironmentForScope(c BuildContext, environment []string, s *goCommandScope) ([]string, error) {
	if s.real.path != c.Go || s.real.digest != c.GoSHA {
		return nil, unsupported("compiler differs from captured build context")
	}
	if c.GoShim == "" || c.Inputs[c.GoShim] == "" || s.program.path != c.GoShim || s.program.digest != c.Inputs[c.GoShim] {
		return nil, unsupported("shim differs from captured build context")
	}
	// The binding, not the caller's transport hints, owns these values. Match
	// RunGoCommand's child environment without restoring the parent's environment.
	child := replaceEnv(environment, realGoEnv, c.Go)
	return replaceEnv(child, shimEnv, c.GoShim), nil
}

func environmentNameEqual(a, b, goos string) bool {
	return a == b || goos == "windows" && strings.EqualFold(a, b)
}
