package codex

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// prepareJournal deliberately does not use validateGrantDirectory. Its anchor
// is the enrolled runtime, independent of the common Git directory.
func (m *managedWorkspace) prepareJournal(root *os.Root, journal string, paths launchCachePaths, selected cliexec.AdhocPaths) error {
	// Ad hoc enrollment keeps issuer material outside the runtime
	// (adhoclease.ValidateIssuerPlacement). Grant exactly its maintenance
	// child so sibling state such as workers stays outside this grant.
	if journal != filepath.Join(root.Name(), "maintenance") || !filepath.IsAbs(selected.Home) {
		return errors.New("expected the enrolled runtime maintenance directory and absolute user home")
	}
	if paths.temp != selected.Temp || paths.temp != selected.GoTemp {
		return errors.New("private scratch does not match engine temporary directories")
	}
	protected := append(slices.Clone(m.overrides.roots), m.git.RootDir, m.git.SourceRoot, m.git.CommonDir, paths.goBuild, paths.temp)
	if err := validateCachePath(journal, nil); err != nil {
		return err
	}
	for _, other := range protected {
		if overlapsDirectory(journal, other) {
			return fmt.Errorf("journal %q overlaps %q", journal, other)
		}
	}
	homes := []string{filepath.Join(selected.Home, ".codex")}
	if selected.CodexHome != "" {
		homes = append(homes, selected.CodexHome)
	}
	grants := append(slices.Clone(m.overrides.roots), m.git.RootDir, paths.goBuild, paths.temp, journal)
	if err := protectLogin(config.ConfigDir(selected.Home), grants, root.Name()); err != nil {
		return err
	}
	for _, home := range homes {
		if err := protectLogin(home, grants, ""); err != nil {
			return err
		}
	}
	if err := runtimepath.EnsurePrivateChild(root, "maintenance"); err != nil {
		return err
	}
	for _, path := range []string{journal, paths.temp} {
		physical, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if path != physical {
			return fmt.Errorf("redirected sandbox directory %q", path)
		}
	}
	anchored, err := root.Lstat("maintenance")
	if err != nil {
		return err
	}
	named, err := os.Lstat(journal)
	if err != nil || !os.SameFile(anchored, named) || !named.IsDir() || named.Mode().Perm() != 0700 {
		return fmt.Errorf("journal changed during launch: %q", journal)
	}
	return nil
}

func protectLogin(home string, grants []string, runtimeRoot string) error {
	if !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return errors.New("engine login directory must be clean and absolute")
	}
	auth := filepath.Join(home, "auth.json")
	for _, location := range []string{home, auth} {
		canonical, err := coreexecutor.CanonicalWorktreePath(location)
		if err != nil {
			return err
		}
		info, err := os.Stat(location)
		if err != nil {
			if !os.IsNotExist(err) {
				return err
			}
			if _, linkErr := os.Lstat(location); !os.IsNotExist(linkErr) {
				return fmt.Errorf("unresolved login path %q", location)
			}
		} else if location == auth {
			if err := storepaths.RequireRegularSingleLink(info); err != nil {
				return fmt.Errorf("unsafe login file %q: %w", auth, err)
			}
		}
		// Only the weft directory can host runtime grants. Keep both
		// directions protected for auth.json and every Codex login path.
		for _, grant := range grants {
			insideRuntime := location == home && runtimeRoot != "" && pathContains(runtimeRoot, grant) && grant != runtimeRoot
			for _, path := range []string{location, canonical} {
				if containsDirectory(grant, path) || (!insideRuntime && containsDirectory(path, grant)) {
					return fmt.Errorf("writable directory %q overlaps protected user state: select an external %s before dispatch", grant, runtimepath.Env)
				}
			}
		}
	}
	return nil
}

// Compare existing ancestor identities as well as components. EvalSymlinks
// alone can preserve different spellings of the same case-insensitive name.
func overlapsDirectory(a, b string) bool {
	return containsDirectory(a, b) || containsDirectory(b, a)
}

func containsDirectory(parent, child string) bool {
	return pathContains(parent, child) || containsIdentity(parent, child)
}

func containsIdentity(parent, child string) bool {
	info, err := os.Stat(parent)
	if err != nil {
		return !os.IsNotExist(err)
	}
	for {
		other, err := os.Stat(child)
		if err == nil && os.SameFile(info, other) {
			return true
		}
		if err != nil && !os.IsNotExist(err) {
			return true
		}
		next := filepath.Dir(child)
		if next == child {
			return false
		}
		child = next
	}
}
