// Package storepaths owns selected-store filesystem policy.
package storepaths

import (
	"fmt"
	"os"
	"path/filepath"
)

// ExpectedStoreRefusal identifies an absent selected file, rather than a failed
// plugin startup. The CLI may suppress startup inventory for this error only.
type ExpectedStoreRefusal struct {
	Path, Canonical               string
	CanonicalMatch, Uninitialized bool
}

func (e *ExpectedStoreRefusal) Error() string {
	if e.Uninitialized {
		return fmt.Sprintf("store %q does not exist and this project is not initialized (no .weft/config.json): run weft init", e.Path)
	}
	if e.Canonical == "" {
		return fmt.Sprintf("store %q does not exist; no project root is available to determine its canonical path. Check --db or WEFT_DB", e.Path)
	}
	if !e.CanonicalMatch && e.Path != e.Canonical {
		return fmt.Sprintf("store %q does not exist; the canonical store is %q. Check --db or WEFT_DB; if this directory is uninitialized, run weft init", e.Path, e.Canonical)
	}
	return fmt.Sprintf("store %q does not exist; check --db or WEFT_DB, or run a write command to initialize it", e.Path)
}

// ReadPolicy describes a selected path without opening or creating its store.
type ReadPolicy struct {
	Path, Canonical         string
	Absent, CanonicalAbsent bool
	AllowEmptyWhenAbsent    bool
	RefusalMessage          string
}

// EvaluateRead permits absent reads only at an initialized project's canonical path.
// The caller supplies the resolved project root; selection never discovers a root.
func EvaluateRead(selected, projectRoot string, stat func(string) (os.FileInfo, error)) (ReadPolicy, error) {
	resolved, err := filepath.Abs(selected)
	if err != nil {
		return ReadPolicy{}, fmt.Errorf("resolving store path %q: %w", selected, err)
	}
	policy := ReadPolicy{Path: resolved}
	if projectRoot != "" {
		policy.Canonical, err = filepath.Abs(ForProjectStore("", projectRoot).ProjectDB())
		if err != nil {
			return policy, err
		}
	}
	_, statErr := stat(resolved)
	if statErr != nil && !os.IsNotExist(statErr) {
		return policy, fmt.Errorf("no storage backend available: inspecting store %q: %w", resolved, statErr)
	}
	policy.Absent = os.IsNotExist(statErr)
	canonical, matches, initialized, err := canonicalStorePath(resolved, projectRoot, stat)
	policy.Canonical = canonical
	if err != nil {
		if policy.Absent {
			return policy, err
		}
		// Existing access does not depend on the initialization marker.
		policy.RefusalMessage = fmt.Sprintf("store %q does not exist; the canonical store is %q; cannot determine absent-read permission: %v. Check filesystem permissions and --db or WEFT_DB", resolved, canonical, err)
		return policy, nil
	}
	policy.AllowEmptyWhenAbsent = matches && initialized
	policy.CanonicalAbsent = policy.Absent && policy.AllowEmptyWhenAbsent
	if !policy.AllowEmptyWhenAbsent {
		refusal := &ExpectedStoreRefusal{Path: resolved, Canonical: canonical, CanonicalMatch: matches, Uninitialized: matches && !initialized}
		policy.RefusalMessage = refusal.Error()
		if policy.Absent {
			return policy, refusal
		}
	}
	return policy, nil
}

// canonicalStorePath compares path identity and a regular initialization marker.
// It uses the already resolved root, never discovers a root from the store path.
func canonicalStorePath(selected, root string, stat func(string) (os.FileInfo, error)) (canonical string, matches, initialized bool, err error) {
	if root == "" {
		return "", false, false, nil
	}
	canonical, err = filepath.Abs(ForProjectStore("", root).ProjectDB())
	if err != nil {
		return "", false, false, err
	}
	a, err := normalizeStorePath(selected, 0)
	if err != nil {
		return canonical, false, false, fmt.Errorf("resolving store path %q: %w", selected, err)
	}
	b, err := normalizeStorePath(canonical, 0)
	if err != nil {
		return canonical, false, false, fmt.Errorf("resolving canonical store path %q: %w", canonical, err)
	}
	matches = a == b
	marker, err := stat(filepath.Join(root, DirName, "config.json"))
	if os.IsNotExist(err) {
		return canonical, matches, false, nil
	}
	if err != nil {
		return canonical, matches, false, fmt.Errorf("inspecting initialization marker: %w", err)
	}
	return canonical, matches, marker.Mode().IsRegular(), nil
}

// NormalizeStorePath resolves physical path spelling, including symlink aliases
// and missing suffixes, without opening or creating a store.
func NormalizeStorePath(path string) (string, error) { return normalizeStorePath(path, 0) }

// normalizeStorePath resolves physical prefixes and dangling leaf aliases while
// preserving missing suffixes. It does not discard permission or symlink errors.
func normalizeStorePath(path string, depth int) (string, error) {
	if depth > 255 {
		return "", fmt.Errorf("too many path components or symbolic links")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(abs)
	if os.IsNotExist(err) {
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", err
		}
		resolved, err := normalizeStorePath(parent, depth+1)
		if err != nil {
			return "", err
		}
		return filepath.Join(resolved, filepath.Base(abs)), nil
	}
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(abs)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(abs), target)
		}
		return normalizeStorePath(target, depth+1)
	}
	return filepath.EvalSymlinks(abs)
}
