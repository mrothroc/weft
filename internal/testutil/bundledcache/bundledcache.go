// Package bundledcache tells a test where a host materializes bundled plugins
// for a cache base the test selected.
//
// A nonempty WEFT_BUNDLED_PLUGIN_CACHE names a base, not the cache itself: the
// host materializes into the base's generation sibling, so an older host that
// still uses the base never shares a cache entry with this one. Tests that read
// the materialized payload must look there. internal/plugin's
// TestBundledCache_SeparatesLegacyGeneration pins this helper to the host's selection.
package bundledcache

import "wefthq.dev/weft/internal/worker/runtimepath"

// OverrideRoot returns the directory a host materializes into when
// WEFT_BUNDLED_PLUGIN_CACHE is set to base.
func OverrideRoot(base string) string {
	return base + runtimepath.BundledCacheGenerationSuffix
}
