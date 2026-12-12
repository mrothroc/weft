package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/internal/install"
)

// managedAssetPaths lists the whole files the installer's managed index
// records for this scope. A read failure yields nothing: the hint is advice,
// and the install's own result already reports asset errors.
func managedAssetPaths(ins install.ClientInstaller, scope install.Scope, root string) []string {
	asAsset, ok := ins.(install.AssetCapableInstaller)
	if !ok {
		return nil
	}
	paths, err := install.ManagedFilePaths(asAsset, install.AssetContext{Scope: scope, ProjectRoot: root, WeftVersion: effectiveVersion()})
	if err != nil {
		return nil
	}
	return paths
}

// printGitignoreHint prints a copyable .gitignore block for the files a
// project-scope install wrote inside the repository. They hold this machine's
// paths and install state, and a committed copy without this machine's index
// is treated as user-authored on other clones, so later installs never update
// it. The hint is printed, never written: the repository's .gitignore belongs
// to its owner and usually exists already, and weft does not rewrite it.
func printGitignoreHint(out io.Writer, root string, written []string) {
	var lines []string
	for _, path := range written {
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." {
			continue // outside the repository: nothing to ignore here
		}
		rel = filepath.ToSlash(rel)
		if filepath.Base(rel) == "SKILL.md" {
			rel = filepath.ToSlash(filepath.Dir(rel)) + "/" // one skill per directory
		}
		lines = append(lines, rel)
	}
	if len(lines) == 0 {
		return
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	_, _ = fmt.Fprintf(out, "\nKeep these machine-local files out of Git; add them to .gitignore:\n%s\nRun weft install on each machine instead of committing them.\n", strings.Join(lines, "\n"))
}
