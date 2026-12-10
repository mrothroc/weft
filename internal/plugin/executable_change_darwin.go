//go:build darwin

package plugin

import (
	"os"
	"syscall"
)

func sameExecutableChangeTime(a, b os.FileInfo) bool {
	left, ok := a.Sys().(*syscall.Stat_t)
	right, other := b.Sys().(*syscall.Stat_t)
	return ok && other && left.Ctimespec == right.Ctimespec
}
