package skillmetadata

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

func manifests(root, subtree string) ([]Result, error) {
	var paths []string
	for _, ext := range []string{"yaml", "json"} {
		matches, err := filepath.Glob(filepath.Join(root, subtree, "*", "plugin."+ext))
		if err != nil {
			return nil, err
		}
		paths = append(paths, matches...)
	}
	sort.Strings(paths)
	var results []Result
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		result, err := PrepareManifest(path, data)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return results, nil
}

func canonical(root string) ([]Result, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("root is not a directory: %s", root)
	}
	results, err := manifests(root, "plugins")
	if err != nil {
		return nil, err
	}
	count := 0
	for _, result := range results {
		count += len(result.Skills)
	}
	if count == 0 {
		return nil, policy("no managed skills found under plugins")
	}
	return results, nil
}

// GenerateRoot prepares the entire canonical corpus before writing any manifest.
// The excluded manifest is owned by another generator using PrepareManifest.
func GenerateRoot(root, exclude string) (int, error) {
	results, err := canonical(root)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, result := range results {
		count += len(result.Skills)
		rel, err := filepath.Rel(root, result.Path)
		if err != nil {
			return count, err
		}
		if exclude != "" && filepath.Clean(rel) == filepath.Clean(exclude) {
			continue
		}
		if err := WriteResult(result); err != nil {
			return count, err
		}
	}
	return count, nil
}

func skillKey(s Skill) string { return s.Plugin + "/" + s.ID }

func mismatch(path string, s Skill, actual, expected string) string {
	return fmt.Sprintf("%s: %s source %s: shipped %q differs from frontmatter %q", path, skillKey(s), s.SourcePath, actual, expected)
}

// CheckRoot checks published metadata and staged bodies against canonical sources.
// It never repairs files, including fixtures with two matching stale staged copies.
func CheckRoot(root string) ([]string, error) {
	results, err := canonical(root)
	if err != nil {
		return nil, err
	}
	sources := make(map[string]Skill)
	var findings []string
	for _, result := range results {
		for _, s := range result.Skills {
			key := skillKey(s)
			if prev, ok := sources[key]; ok && (prev.Path != s.Path || prev.Expected != s.Expected) {
				return nil, policy("conflicting source declarations for %s", key)
			}
			sources[key] = s
			if s.Actual != s.Expected {
				findings = append(findings, mismatch(result.Path, s, s.Actual, s.Expected))
			}
		}
	}
	staged, err := manifests(root, "internal/plugin/bundled/staged")
	if err != nil {
		return nil, err
	}
	for _, result := range staged {
		for _, s := range result.Skills {
			canonical, ok := sources[skillKey(s)]
			if !ok || canonical.Path != s.Path {
				return nil, policy("%s: unknown staged source %s", result.Path, skillKey(s))
			}
			if s.Actual != canonical.Expected {
				findings = append(findings, mismatch(result.Path, canonical, s.Actual, canonical.Expected))
			}
			if s.Expected != canonical.Expected {
				findings = append(findings, mismatch(s.SourcePath, canonical, s.Expected, canonical.Expected))
			}
		}
	}
	return findings, nil
}
