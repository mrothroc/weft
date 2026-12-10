package plugin

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

const (
	SourceProject  = "project"
	SourceUser     = "user"
	SourceEmbedded = "embedded"
)

// DiscoveredPlugin represents a plugin found on disk or embedded in the binary.
type DiscoveredPlugin struct {
	Manifest *Manifest
	Dir      string // absolute path to plugin directory (empty for embedded)
	Source   string // SourceProject, SourceUser, or SourceEmbedded
}

// Discover scans plugin directories and returns all discovered plugins.
// Project-local plugins (projectRoot/.weft/plugins/) take precedence over
// user-global plugins (~/.weft/plugins/) with the same name.
// Dot-directories are ignored. Duplicate names within one source always fail
// discovery. By default, invalid plugins are logged and skipped. Set strict=true
// to fail on the first error.
func Discover(projectRoot string, strict ...bool) ([]DiscoveredPlugin, error) {
	failFast := len(strict) > 0 && strict[0]
	seen := make(map[string]bool)
	var result []DiscoveredPlugin

	// Scan project-local plugins first.
	if projectRoot != "" {
		projectPluginsDir := filepath.Join(projectRoot, ".weft", "plugins")
		found, err := scanPluginDir(projectPluginsDir, SourceProject, failFast)
		if err != nil {
			return nil, err
		}
		for _, dp := range found {
			seen[dp.Manifest.Name] = true
			result = append(result, dp)
		}
	}

	// Scan user-global plugins.
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("determining home directory: %w", err)
	}
	userPluginsDir := filepath.Join(home, ".weft", "plugins")
	found, err := scanPluginDir(userPluginsDir, SourceUser, failFast)
	if err != nil {
		return nil, err
	}
	for _, dp := range found {
		if !seen[dp.Manifest.Name] {
			result = append(result, dp)
		}
	}

	return result, nil
}

func scanPluginDir(dir string, source string, failFast bool) ([]DiscoveredPlugin, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		if failFast {
			return nil, fmt.Errorf("reading plugin directory %s: %w", dir, err)
		}
		slog.Warn("skipping plugin directory", "dir", dir, "error", err)
		return nil, nil
	}

	dirsByName := make(map[string]string)
	var result []DiscoveredPlugin
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		manifestPath := filepath.Join(dir, entry.Name(), "plugin.yaml")
		data, err := os.ReadFile(manifestPath)
		if err != nil {
			if os.IsNotExist(err) {
				continue // skip directories without plugin.yaml
			}
			if failFast {
				return nil, fmt.Errorf("reading %s: %w", manifestPath, err)
			}
			slog.Warn("skipping plugin", "path", manifestPath, "error", err)
			continue
		}

		m, err := ParseManifest(data)
		if err != nil {
			if failFast {
				return nil, fmt.Errorf("invalid manifest in %s: %w", filepath.Join(dir, entry.Name()), err)
			}
			slog.Warn("skipping plugin with invalid manifest", "dir", entry.Name(), "error", err)
			continue
		}

		absDir, err := filepath.Abs(filepath.Join(dir, entry.Name()))
		if err != nil {
			if failFast {
				return nil, fmt.Errorf("resolving absolute path for %s: %w", entry.Name(), err)
			}
			slog.Warn("skipping plugin", "dir", entry.Name(), "error", err)
			continue
		}
		if firstDir, exists := dirsByName[m.Name]; exists {
			return nil, fmt.Errorf("duplicate plugin name %q in %q and %q", m.Name, firstDir, absDir)
		}
		dirsByName[m.Name] = absDir
		result = append(result, DiscoveredPlugin{
			Manifest: m,
			Dir:      absDir,
			Source:   source,
		})
	}

	return result, nil
}
