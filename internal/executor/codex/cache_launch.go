package codex

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type launchCachePaths struct {
	goBuild           string
	lint              string
	runtimeRoot, temp string
}

func prepareInProcess(ctx context.Context, inv cliexec.Invocation, spec codexArgs, managed *managedWorkspace) (cliexec.Invocation, func()) {
	inv = cliexec.WithInProcessTees(inv)
	layout, admitted := runtimepath.AdhocLayoutFromContext(ctx)
	binding, bound := coreexecutor.LeaseBindingFromContext(ctx)
	if managed == nil || spec.sandbox != defaultSandbox || !admitted || !bound || binding.Run.Placement != "adhoc" {
		return inv, func() {}
	}
	var release func()
	inv.AdhocScratch, release = managed.cacheScratch(layout, spec)
	return inv, release
}

func (m *managedWorkspace) cacheScratch(layout runtimepath.Layout, spec codexArgs) (*cliexec.AdhocLaunchScratch, func()) {
	var root *os.Root
	var goBuild string
	var protected []string
	return &cliexec.AdhocLaunchScratch{
		PrepareParent: func() (string, error) {
			var err error
			root, err = layout.OpenPhysicalRoot()
			if err != nil {
				return "", fmt.Errorf("open Codex cache runtime %q: %w", layout.Root, err)
			}
			layout.Root = root.Name()
			parent := layout.CodexEngineTemp()
			goBuild = layout.CodexGoBuildCache()
			protected = []string{m.git.RootDir, m.git.SourceRoot, m.git.CommonDir, filepath.Join(layout.Root, "maintenance")}
			for _, path := range []string{parent, goBuild} {
				if err := validateCachePath(path, protected); err != nil {
					return "", err
				}
			}
			if err := runtimepath.EnsurePrivateChild(root, filepath.Base(parent)); err != nil {
				return "", err
			}
			return parent, nil
		},
		Prepare: func(temp *os.Root, selected cliexec.AdhocPaths) ([]string, cliexec.RunEnvironmentPaths, error) {
			const lintDir = "golangci-lint"
			paths := launchCachePaths{runtimeRoot: root.Name(), temp: temp.Name(), goBuild: goBuild, lint: filepath.Join(temp.Name(), lintDir)}
			if err := validateCachePath(paths.lint, protected); err != nil {
				return nil, cliexec.RunEnvironmentPaths{}, err
			}
			if err := runtimepath.EnsurePrivateChild(root, filepath.Base(goBuild)); err != nil {
				return nil, cliexec.RunEnvironmentPaths{}, err
			}
			if err := runtimepath.EnsurePrivateChild(temp, lintDir); err != nil {
				return nil, cliexec.RunEnvironmentPaths{}, err
			}
			journal := filepath.Join(root.Name(), "maintenance")
			if err := m.prepareJournal(root, journal, paths, selected); err != nil {
				return nil, cliexec.RunEnvironmentPaths{}, fmt.Errorf("prepare Codex maintenance grant: %w", err)
			}
			spec.workspace.roots = append(slices.Clone(spec.workspace.roots), paths.goBuild, paths.lint, paths.temp, journal)
			spec.caches = &paths
			return buildCodexArgs(spec), cliexec.RunEnvironmentPaths{GoCache: paths.goBuild, GolangCILintCache: paths.lint}, nil
		},
	}, func() {
		if root != nil {
			_ = root.Close()
		}
	}
}

func validateCachePath(path string, protected []string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !utf8.ValidString(path) || strings.ContainsAny(path, "\x00\r\n") {
		return fmt.Errorf("invalid Codex cache directory %q", path)
	}
	if err := validateWritableRootCharacters(path); err != nil {
		return err
	}
	for _, other := range protected {
		if pathContains(other, path) || pathContains(path, other) {
			return fmt.Errorf("cache directory %q for Codex overlaps protected location %q", path, other)
		}
	}
	return nil
}
