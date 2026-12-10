package plugin

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

// The explicit cache setting remains independent of runtime relocation. Even
// with that setting, an invalid runtime layout cannot be silently bypassed.
func validateBundledRuntimeDestination(path string) error {
	if os.Getenv(runtimepath.Env) == "" {
		return nil
	}
	layout, err := runtimepath.Current()
	if err != nil {
		return err
	}
	if os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") != "" {
		return nil
	}
	return runtimepath.ValidateDescendant(layout, path)
}

// Validate the existing cache without creating anything. Refuse aliases even
// in explicit and home caches so reads cannot cross into the legacy generation.
func validateBundledRuntimeCache(root string) error {
	var derived runtimepath.Layout
	if os.Getenv(runtimepath.Env) != "" {
		layout, err := runtimepath.Current()
		if err != nil {
			return err
		}
		if os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") == "" {
			if filepath.Clean(root) != layout.BundledCache() {
				return fmt.Errorf("bundled cache %q does not match runtime cache %q", root, layout.BundledCache())
			}
			derived = layout
		}
	}
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		// Materializers may publish or evict a directory during the walk.
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("bundled cache must not contain symlinks: %q", path)
		}
		if path == root && !entry.IsDir() {
			return fmt.Errorf("bundled cache root %q must be a directory", root)
		}
		if entry.IsDir() && derived.Overridden {
			return runtimepath.ValidateDescendant(derived, path)
		}
		return nil
	})
}

// Preparation is reserved for materialization/repair after read-only verification.
func prepareBundledRuntimeCache(root string) error {
	if err := validateBundledRuntimeCache(root); err != nil {
		return err
	}
	if os.Getenv(runtimepath.Env) != "" && os.Getenv("WEFT_BUNDLED_PLUGIN_CACHE") == "" {
		layout, err := runtimepath.Current()
		if err != nil {
			return err
		}
		if err := runtimepath.EnsureRoot(layout); err != nil {
			return err
		}
	}
	return validateBundledRuntimeCache(root)
}
