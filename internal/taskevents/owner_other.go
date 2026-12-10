//go:build !unix

package taskevents

import "os"

// ownedByCurrentUser is a no-op on non-Unix platforms, where uid-based
// ownership checks do not apply. The symlink and permission-mode checks in
// secureDiscoveryDir still run on all platforms.
func ownedByCurrentUser(os.FileInfo) error { return nil }
