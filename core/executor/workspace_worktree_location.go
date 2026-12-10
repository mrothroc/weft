package executor

import (
	"fmt"
	"path/filepath"
)

// ValidateManagedWorktreeLocation refuses runtime state inside a source checkout
// or its Git common directory. Canonical paths prevent linked aliases and
// symlinks from bypassing the same rule used during managed acquisition.
func ValidateManagedWorktreeLocation(source, common, location string) error {
	paths := []*string{&source, &common, &location}
	for _, path := range paths {
		if !filepath.IsAbs(*path) {
			return fmt.Errorf("managed worktree location requires absolute paths: %q", *path)
		}
		canonical, err := canonicalWorktreePath(*path)
		if err != nil {
			return fmt.Errorf("canonicalize managed worktree location %q: %w", *path, err)
		}
		*path = filepath.FromSlash(canonical)
	}
	if pathInsideWorktree(source, location) || pathInsideWorktree(common, location) {
		return fmt.Errorf("managed worktree path %q must be outside source checkout %q and Git common directory %q", location, source, common)
	}
	return nil
}
