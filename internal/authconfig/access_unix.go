//go:build !windows

package authconfig

import "syscall"

// accessCheckMethod labels the probe semantics of access() on this platform so
// diagnostics can honestly report how PathState.Readable/Writable were derived.
// On unix-like systems the probe is a real access(2) syscall reflecting the
// effective uid/gid and filesystem ACLs.
const accessCheckMethod = "syscall"

// access reports whether the given access mode (read=4, write=2, exec=1, as in
// access(2)) is permitted for the current process on path. On unix-like systems
// it consults the kernel via syscall.Access so the answer reflects the effective
// uid/gid and the filesystem ACL, not just file existence.
func platformAccess(path string, mode uint32) bool {
	return syscall.Access(path, mode) == nil
}
