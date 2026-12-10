//go:build !darwin && !linux

package cli

import "syscall"

// detachSysProcAttr is a no-op on platforms without a Setsid-based session
// detach. The spawned worker still starts; it simply is not reparented into its
// own session. weft ships workers on darwin/linux, so this path is a
// compile-completeness fallback rather than a supported deployment.
func detachSysProcAttr() *syscall.SysProcAttr {
	return nil
}
