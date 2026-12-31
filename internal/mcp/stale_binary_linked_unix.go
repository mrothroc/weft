//go:build unix

package mcp

import (
	"fmt"
	"os"
	"syscall"
)

// Match the device and inode recorded by development-go-build before teardown.
func matchesLinkedSourceIdentity(info os.FileInfo, identity string) bool {
	native, ok := info.Sys().(*syscall.Stat_t)
	return ok && native != nil && fmt.Sprintf("%d.%d", native.Dev, native.Ino) == identity
}
