package cliartifact

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// RepositoryRoot captures lexical location only; list-only and idle children inspect no checkout.
func RepositoryRoot(packagePath string) (string, error) {
	switch packagePath {
	case "internal/cli", "internal/cli/processtest", "internal/cli/recoverytest", "internal/cli/enrolltest", "internal/cli/foregroundtest", "internal/testutil/cliartifact":
	default:
		return "", fmt.Errorf("unknown artifact composition root: %q", packagePath)
	}
	parts := strings.Split(filepath.ToSlash(packagePath), "/")
	root := "."
	for range parts {
		root = filepath.Join(root, "..")
	}
	return filepath.Abs(root)
}
func RepositoryPath(path string) string {
	return filepath.Join(artifacts.root, filepath.FromSlash(path))
}
func AbsRepositoryPath(path string) (string, error) { return filepath.Abs(RepositoryPath(path)) }
func CompilerEnvironment() []string                 { return append([]string(nil), artifacts.env...) }

// FixtureWorkspace allocates a private directory owned by the artifact run.
func FixtureWorkspace(prefix string) (string, error) {
	if artifacts.root == "" {
		return "", fmt.Errorf("fixture workspace requires an artifact run")
	}
	dir, err := artifactDirectory()
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(dir, prefix)
}

func InOriginalCLIDir(cmd *exec.Cmd) *exec.Cmd {
	if cmd.Dir != "" {
		panic("original CLI directory adapter requires an inherited directory")
	}
	cmd.Dir = RepositoryPath("internal/cli")
	return cmd
}
func Run(root string, run func() int) int {
	if root == "" || !filepath.IsAbs(root) {
		fmt.Fprintln(os.Stderr, "artifact runner requires an explicit absolute repository root")
		return 1
	}
	// TestMain-only composition: no parallel test has started, and restoration
	// occurs only after m.Run has joined every parallel test and cleanup.
	restore, err := installGoOwner()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer restore()
	return runWithArtifacts(root, func() int {
		scope, err := newGoCommandScope(artifacts.env, root)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		commandScope = scope
		defer func() { commandScope = nil }()
		if os.Getenv(attestEnv) == "1" {
			if err := attestDriver(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 2
			}
			return 0
		}
		return run()
	})
}
func SharedHost(t *testing.T) string { t.Helper(); return sharedHost(t) }
func SharedArtifact(t *testing.T, target string, flags []string, overlay map[string][]byte, warm []string) string {
	t.Helper()
	return sharedArtifact(t, target, flags, overlay, warm)
}
func BuildArtifact(ctx context.Context, target string, flags []string, overlay map[string][]byte, warm []string) (string, error) {
	if err := waitGo(); err != nil {
		return "", err
	}
	return buildArtifact(ctx, target, flags, overlay, warm)
}
func BuildArtifactEnvironment(ctx context.Context, target string, flags []string, overlay map[string][]byte, warm, environment []string) (string, error) {
	if err := waitGo(); err != nil {
		return "", err
	}
	return buildArtifactEnvironment(ctx, target, flags, overlay, warm, environment)
}
func ArtifactKey(target string, flags []string, overlay map[string][]byte, warm []string) string {
	return artifactKey(target, flags, overlay, warm)
}
func ArtifactKeyEnvironment(target string, flags []string, overlay map[string][]byte, warm, environment []string) string {
	return artifactKeyEnvironment(target, flags, overlay, warm, environment)
}
func CompilerEnvironmentKey(environment []string) []string {
	return compilerEnvironmentKey(environment)
}
func ParallelProcess(t *testing.T)               { t.Helper(); parallelProcess(t) }
func ParallelProcessParent(t *testing.T)         { t.Helper(); parallelProcessParent(t) }
func StorageCacheEligible(name string) bool      { return storageCacheEligible(name) }
func WarmStorageCache(t *testing.T) string       { t.Helper(); return warmStorageCache(t) }
func IsFixtureCompileCommand(cmd *exec.Cmd) bool { return isFixtureCompileCommand(cmd) }
func RunFixtureCompile(cmd *exec.Cmd) ([]byte, error) {
	if isFixtureCompileCommand(cmd) {
		if err := validateOwnedGoCommand(cmd); err != nil {
			return nil, err
		}
		if err := waitGo(); err != nil {
			return nil, err
		}
	}
	return runFixtureCompile(cmd)
}
func RunFixtureGoOutput(cmd *exec.Cmd) ([]byte, error) {
	if cmd == nil || len(cmd.Args) != 3 || cmd.Args[1] != "env" ||
		(cmd.Args[2] != "GOMODCACHE" && cmd.Args[2] != "GOCACHE") {
		return nil, unsupported("fixture Go output requires env GOMODCACHE or env GOCACHE")
	}
	if err := validateOwnedGoCommand(cmd); err != nil {
		return nil, err
	}
	if err := waitGo(); err != nil {
		return nil, err
	}
	// Go owns synchronization for toolchain selection and cache metadata.
	return cmd.Output()
}
func RunSharedCompile(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	if err := waitGo(); err != nil {
		return nil, err
	}
	return runSharedCompile(ctx, cmd)
}
func SharedCompileOutputPath(directory, requested string) string {
	return sharedCompileOutputPath(directory, requested)
}

// Keep platform-specific executable naming centralized for the private Go owner.
func executableName(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}
