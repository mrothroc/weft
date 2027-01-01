//go:build !unix

package mcp

import "os"

// Windows and other non-Unix hosts cannot verify the recorded Unix device
// and inode. A matching path alone cannot establish repository identity.
func matchesLinkedSourceIdentity(os.FileInfo, string) bool {
	return false
}
