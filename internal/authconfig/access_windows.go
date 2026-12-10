//go:build windows

package authconfig

import "os"

// accessCheckMethod labels the probe semantics of access() on this platform so
// diagnostics can honestly report how PathState.Readable/Writable were derived.
// On Windows the probe is existence-only (see access below), so consumers must
// NOT read Readable/Writable as verified ACL permissions.
const accessCheckMethod = "existence-only"

// access reports whether path is accessible. Windows has no access(2) syscall
// (syscall.Access is undefined for GOOS=windows), so we fall back to an
// existence check via os.Stat. The mode argument is accepted for signature
// parity with the unix implementation but is NOT consulted: a finer-grained
// permission probe on Windows would require the ACL APIs (GetFileSecurity +
// AccessCheck), which are error-prone to get exactly right; a half-correct ACL
// probe would be worse than honestly labeling the result. Instead the existence-
// only semantics are surfaced via PathState.AccessCheck=="existence-only" so the
// diagnostics never CLAIM a verified "readable" when only existence was checked.
// This matches the prior runtime.GOOS=="windows" branch behavior, now selected
// at compile time so the unix syscall reference never reaches the Windows build.
func platformAccess(path string, _ uint32) bool {
	_, err := os.Stat(path)
	return err == nil
}
