//go:build !unix

package runtimepath

import "os"

// Overrides require a platform on which private directory ownership is verifiable.
func rootOwnedByUser(info os.FileInfo) bool { return false }
