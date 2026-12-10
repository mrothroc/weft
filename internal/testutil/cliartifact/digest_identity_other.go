//go:build !darwin && !linux

package cliartifact

import "os"

// Unsupported native identities are uncached; their device placeholder is zero.
type digestDevice = uint64

// Without a native change-time identity, preserve uncached verification.
func digestFileIdentity(info os.FileInfo) (digestIdentity, bool) {
	return digestIdentity{size: info.Size(), mtime: info.ModTime().UnixNano()}, false
}
