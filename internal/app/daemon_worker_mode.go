package app

import (
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/internal/plugin"
)

// TrustedDaemonOperatorSource is the single source/path/transport admission rule.
func TrustedDaemonOperatorSource(source, dir, transportKind, root string) bool {
	return source != plugin.SourceProject && transportKind == "stdio" && !PluginDirIsWithinProjectPluginsDir(dir, root)
}

func PluginDirIsWithinProjectPluginsDir(pluginDir, projectRoot string) bool {
	if pluginDir == "" || projectRoot == "" {
		return false
	}
	projectPluginsDir, err := filepath.Abs(filepath.Join(projectRoot, ".weft", "plugins"))
	if err != nil {
		return false
	}
	candidate, err := filepath.Abs(pluginDir)
	if err != nil {
		return false
	}
	// Defense-in-depth for the worker credential trust gate: when paths exist,
	// compare their physical realpaths so symlinked plugin dirs cannot evade the
	// project-local plugin rejection. EvalSymlinks fails for missing leaves, so
	// resolve the deepest existing ancestor and re-join the missing suffix. That
	// keeps both operands in the same physical namespace for symlinked prefixes
	// such as macOS /var -> /private/var while preserving lexical fallback when
	// no useful ancestor can be resolved.
	projectPluginsDir = resolvePhysicalPrefixOrAbs(projectPluginsDir)
	candidate = resolvePhysicalPrefixOrAbs(candidate)
	rel, err := filepath.Rel(projectPluginsDir, candidate)
	if err != nil {
		return false
	}
	return rel == "." || (!filepath.IsAbs(rel) && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func resolvePhysicalPrefixOrAbs(absPath string) string {
	cleanPath := filepath.Clean(absPath)
	if resolved, err := filepath.EvalSymlinks(cleanPath); err == nil {
		return resolved
	}

	var missing []string
	for current := cleanPath; ; {
		parent := filepath.Dir(current)
		if parent == current {
			return cleanPath
		}
		missing = append(missing, filepath.Base(current))
		current = parent
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved
		}
	}
}
