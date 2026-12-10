package plugin

import (
	"fmt"
	"runtime"
)

// SelectPlatformBinary determines the binary path to use for a plugin.json
// manifest with platform-specific entries. It implements the selection
// algorithm from specs/plugin/package-format.md:
//
//  1. If platforms contains a key matching runtime.GOOS/runtime.GOARCH,
//     return that entry's binary_path.
//  2. Otherwise fall back to entry_point.
//  3. If neither resolves, return an error.
func SelectPlatformBinary(pm *PackageManifest) (string, error) {
	return selectPlatformBinaryForOS(pm, runtime.GOOS, runtime.GOARCH)
}

// selectPlatformBinaryForOS is the testable core of SelectPlatformBinary.
// It accepts explicit os/arch parameters instead of reading runtime globals.
func selectPlatformBinaryForOS(pm *PackageManifest, goos, goarch string) (string, error) {
	if len(pm.Platforms) > 0 {
		key := goos + "/" + goarch
		if entry, ok := pm.Platforms[key]; ok {
			return entry.BinaryPath, nil
		}
	}
	// Fall back to entry_point.
	if pm.EntryPoint != "" {
		return pm.EntryPoint, nil
	}
	return "", fmt.Errorf("no binary available for platform %s/%s and no entry_point defined", goos, goarch)
}
